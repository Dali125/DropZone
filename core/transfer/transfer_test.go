package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dropzone/core/identity"
	"dropzone/core/protocol"
	"dropzone/core/security"
)

func newPairedSessions(t *testing.T) (*identity.Identity, *identity.Identity, *security.PeerSession, *security.PeerSession) {
	t.Helper()
	idA, err := identity.LoadOrCreate("", "Sender")
	if err != nil {
		t.Fatal(err)
	}
	idB, err := identity.LoadOrCreate("", "Receiver")
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })

	infoA := security.LocalDeviceInfo{DeviceName: "SenderPC", DeviceType: "desktop", OS: "windows", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	infoB := security.LocalDeviceInfo{DeviceName: "ReceiverPhone", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}

	var sessB *security.PeerSession
	var errB error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sessB, errB = security.HandshakeResponder(c2, idB, infoB, security.NewReplayCache(), 5*time.Second)
	}()
	sessA, errA := security.HandshakeInitiator(c1, idA, infoA, idB.DeviceID, []string{"tls_exporter_v1"}, 5*time.Second)
	wg.Wait()
	if errA != nil || errB != nil {
		t.Fatalf("handshake failed: A=%v B=%v", errA, errB)
	}
	return idA, idB, sessA, sessB
}

func TestFolderTransferDuplicateRenameAndZeroByteFile(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	stateDir := t.TempDir()

	// Create nested folder with binary file (~700 KiB > multiple chunks) + 0-byte file
	subDir := filepath.Join(srcDir, "Trip")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("DropZoneChunkTest-0123456789ABCDEF"), 22000) // ~748 KiB
	binPath := filepath.Join(subDir, "video.bin")
	if err := os.WriteFile(binPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	emptyPath := filepath.Join(subDir, "empty.txt")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-populate a colliding file in destination to verify auto_rename
	if err := os.MkdirAll(filepath.Join(dstDir, "Trip"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "Trip", "video.bin"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}

	idA, idB, sessA, sessB := newPairedSessions(t)
	tid := "019376a0-8f12-7000-8000-000000000011"
	manifest, localMap, err := BuildManifest(tid, idA.DeviceID, idB.DeviceID, []string{subDir}, protocol.MinChunkSize)
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}

	sendStore, _ := LoadStore(filepath.Join(stateDir, "send.json"))
	recvStore, _ := LoadStore(filepath.Join(stateDir, "recv.json"))
	sendEng := NewEngine(idA.DeviceID, sendStore, Callbacks{})
	recvEng := NewEngine(idB.DeviceID, recvStore, Callbacks{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	recvErrCh := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB.Conn)
		if err != nil {
			recvErrCh <- err
			return
		}
		var req protocol.TransferRequestBody
		if err := unmarshalJSON(env.Body, &req); err != nil {
			recvErrCh <- err
			return
		}
		recvErrCh <- recvEng.Receive(ctx, sessB, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	err = sendEng.Send(ctx, sessA, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		PeerName:       sessA.PeerName,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if rErr := <-recvErrCh; rErr != nil {
		t.Fatalf("Receive: %v", rErr)
	}

	gotBytes, err := os.ReadFile(filepath.Join(dstDir, "Trip", "video (1).bin"))
	if err != nil {
		t.Fatalf("expected auto-renamed video (1).bin: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatal("received payload mismatch")
	}
	if st, err := os.Stat(filepath.Join(dstDir, "Trip", "empty.txt")); err != nil || st.Size() != 0 {
		t.Fatalf("expected 0-byte empty.txt, got err=%v", err)
	}
}

func TestPauseAndResumeSkipsVerifiedChunks(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	stateDir := t.TempDir()

	// 8 MiB file at 64 KiB chunk size = 128 chunks
	data := bytes.Repeat([]byte{0x5A, 0xA5, 0x11, 0x22}, 2*1024*1024)
	srcPath := filepath.Join(srcDir, "large.bin")
	if err := os.WriteFile(srcPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	sendStore, _ := LoadStore(filepath.Join(stateDir, "send.json"))
	recvStore, _ := LoadStore(filepath.Join(stateDir, "recv.json"))
	idA, idB, sessA1, sessB1 := newPairedSessions(t)
	tid := "019376a0-8f12-7000-8000-000000000022"
	manifest, localMap, err := BuildManifest(tid, idA.DeviceID, idB.DeviceID, []string{srcPath}, protocol.MinChunkSize)
	if err != nil {
		t.Fatal(err)
	}

	var sendEng *Engine
	pausedOnce := false
	sendEng = NewEngine(idA.DeviceID, sendStore, Callbacks{
		OnProgress: func(p ProgressUpdate) {
			if !pausedOnce && p.BytesTransferred >= 64*1024 {
				pausedOnce = true
				go sendEng.RequestControl(tid, protocol.ControlPause)
			}
		},
	})
	recvEng := NewEngine(idB.DeviceID, recvStore, Callbacks{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	recvErrCh := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB1.Conn)
		if err != nil {
			recvErrCh <- err
			return
		}
		var req protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &req)
		recvErrCh <- recvEng.Receive(ctx, sessB1, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	err = sendEng.Send(ctx, sessA1, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	})
	if err != nil {
		t.Fatalf("paused Send returned error: %v", err)
	}
	if rErr := <-recvErrCh; rErr != nil {
		t.Fatalf("paused Receive returned error: %v", rErr)
	}

	recRecv, ok := recvStore.Get(tid)
	if !ok || recRecv.State != StatePaused || len(recRecv.VerifiedRanges[1]) == 0 {
		t.Fatalf("expected paused receiver state with verified chunks, got %+v", recRecv)
	}

	// Now resume over a fresh TLS session using same identities & transfer_id
	c3, c4 := net.Pipe()
	defer func() { _ = c3.Close(); _ = c4.Close() }()
	infoA := security.LocalDeviceInfo{DeviceName: "SenderPC", DeviceType: "desktop", OS: "windows", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	infoB := security.LocalDeviceInfo{DeviceName: "ReceiverPhone", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	var sessB2 *security.PeerSession
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sessB2, _ = security.HandshakeResponder(c4, idB, infoB, security.NewReplayCache(), 5*time.Second)
	}()
	sessA2, err := security.HandshakeInitiator(c3, idA, infoA, idB.DeviceID, []string{"tls_exporter_v1"}, 5*time.Second)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}

	sendEng2 := NewEngine(idA.DeviceID, sendStore, Callbacks{})
	recvErr2 := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB2.Conn)
		if err != nil {
			recvErr2 <- err
			return
		}
		var req protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &req)
		recvErr2 <- recvEng.Receive(ctx, sessB2, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	if err := sendEng2.Send(ctx, sessA2, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	}); err != nil {
		t.Fatalf("resumed Send: %v", err)
	}
	if rErr := <-recvErr2; rErr != nil {
		t.Fatalf("resumed Receive: %v", rErr)
	}

	got, err := os.ReadFile(filepath.Join(dstDir, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	gotSum := sha256.Sum256(got)
	if hex.EncodeToString(gotSum[:]) != manifest.Files[0].SHA256 {
		t.Fatal("resumed file sha256 mismatch")
	}
}

func TestCancelDeletesStagingTempFiles(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	stateDir := t.TempDir()

	data := bytes.Repeat([]byte{0x33, 0x44, 0x55, 0x66}, 2*1024*1024) // 8 MiB
	srcPath := filepath.Join(srcDir, "cancel.bin")
	if err := os.WriteFile(srcPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	idA, idB, sessA, sessB := newPairedSessions(t)
	tid := "019376a0-8f12-7000-8000-000000000033"
	manifest, localMap, err := BuildManifest(tid, idA.DeviceID, idB.DeviceID, []string{srcPath}, protocol.MinChunkSize)
	if err != nil {
		t.Fatal(err)
	}

	sendStore, _ := LoadStore(filepath.Join(stateDir, "send.json"))
	recvStore, _ := LoadStore(filepath.Join(stateDir, "recv.json"))
	var sendEng *Engine
	cancelled := false
	sendEng = NewEngine(idA.DeviceID, sendStore, Callbacks{
		OnProgress: func(p ProgressUpdate) {
			if !cancelled && p.BytesTransferred >= 64*1024 {
				cancelled = true
				go sendEng.RequestControl(tid, protocol.ControlCancel)
			}
		},
	})
	recvEng := NewEngine(idB.DeviceID, recvStore, Callbacks{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	recvErrCh := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB.Conn)
		if err != nil {
			recvErrCh <- err
			return
		}
		var req protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &req)
		recvErrCh <- recvEng.Receive(ctx, sessB, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	if err := sendEng.Send(ctx, sessA, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if rErr := <-recvErrCh; rErr != nil {
		t.Fatalf("Receive: %v", rErr)
	}

	if _, err := os.Stat(filepath.Join(dstDir, "cancel.bin")); !os.IsNotExist(err) {
		t.Fatal("cancelled file must never appear in destination")
	}
	if _, err := os.Stat(filepath.Join(dstDir, ".dropzone-staging")); !os.IsNotExist(err) {
		t.Fatal("staging directory should be removed after cancel cleanup")
	}
}

func TestCorruptChunkRejectedWithoutPublishing(t *testing.T) {
	dstDir := t.TempDir()
	stateDir := t.TempDir()
	idA, idB, sessA, sessB := newPairedSessions(t)

	tid := "019376a0-8f12-7000-8000-000000000044"
	payload := bytes.Repeat([]byte("A"), protocol.MinChunkSize)
	sum := sha256.Sum256(payload)
	req := protocol.TransferRequestBody{
		TransferID:        tid,
		SenderDeviceID:    idA.DeviceID,
		RecipientDeviceID: idB.DeviceID,
		ProtocolVersion:   1,
		ChunkSize:         protocol.MinChunkSize,
		TotalBytes:        int64(len(payload)),
		FileCount:         1,
		Files: []protocol.FileMetadata{
			{
				FileID:     1,
				RelPath:    "corrupt.bin",
				Size:       int64(len(payload)),
				SHA256:     hex.EncodeToString(sum[:]),
				ChunkCount: 1,
			},
		},
	}

	recvStore, _ := LoadStore(filepath.Join(stateDir, "recv.json"))
	recvEng := NewEngine(idB.DeviceID, recvStore, Callbacks{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	recvErrCh := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB.Conn)
		if err != nil {
			recvErrCh <- err
			return
		}
		var gotReq protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &gotReq)
		recvErrCh <- recvEng.Receive(ctx, sessB, gotReq, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	if err := protocol.WriteControl(sessA.Conn, "TRANSFER_REQUEST", "m1", req); err != nil {
		t.Fatal(err)
	}
	respEnv, err := protocol.ReadControl(sessA.Conn)
	if err != nil || respEnv.Type != "TRANSFER_RESPONSE" {
		t.Fatalf("expected TRANSFER_RESPONSE, got %v (%v)", respEnv.Type, err)
	}

	tid16, _ := UUIDTo16(tid)
	framePayload, _ := EncodeChunkPayload(nil, tid16, 1, 0, payload)
	// Flip 1 byte in payload data after computing chunk_sha256
	framePayload[len(framePayload)-1] ^= 0xFF
	if err := protocol.WriteFrame(sessA.Conn, protocol.Frame{
		Type:     protocol.FrameChunkData,
		StreamID: 1,
		Payload:  framePayload,
	}); err != nil {
		t.Fatal(err)
	}

	// Read the ERROR frame returned by receiver over synchronous net.Pipe
	errEnv, err := protocol.ReadControl(sessA.Conn)
	if err != nil || errEnv.Type != "ERROR" {
		t.Fatalf("expected ERROR control frame from receiver, got %v (%v)", errEnv.Type, err)
	}

	rErr := <-recvErrCh
	if rErr == nil {
		t.Fatal("expected ERR_HASH_MISMATCH for corrupted chunk")
	}
	if _, err := os.Stat(filepath.Join(dstDir, "corrupt.bin")); !os.IsNotExist(err) {
		t.Fatal("corrupted file must never appear in destination")
	}
}

func TestCrashRecoverySkipsEveryPublishedFileWithoutAutoRename(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()
	stateDir := t.TempDir()
	crashDir := t.TempDir()

	const totalFiles = 8 // < 16 so coalescing at 16 would have lost all published files
	var paths []string
	for i := 0; i < totalFiles; i++ {
		p := filepath.Join(srcDir, fmt.Sprintf("file-%02d.bin", i))
		data := bytes.Repeat([]byte{byte(i + 1), 0xAB, 0xCD, 0xEF}, 16*1024) // 64 KiB
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	idA, idB, sessA1, sessB1 := newPairedSessions(t)
	tid := "019376a0-8f12-7000-8000-000000000055"
	manifest, localMap, err := BuildManifest(tid, idA.DeviceID, idB.DeviceID, paths, protocol.MinChunkSize)
	if err != nil {
		t.Fatal(err)
	}

	storePath := filepath.Join(stateDir, "recv.json")
	recvStore1, err := LoadStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	recvEng1 := NewEngine(idB.DeviceID, recvStore1, Callbacks{})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	recvErrCh := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB1.Conn)
		if err != nil {
			recvErrCh <- err
			return
		}
		var req protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &req)
		recvErrCh <- recvEng1.Receive(ctx, sessB1, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	// Drive sender manually so we can snapshot the receiver's disk state at the
	// exact instant 5 FILE_COMPLETE messages arrive (simulating SIGKILL mid-transfer).
	if err := protocol.WriteControl(sessA1.Conn, "TRANSFER_REQUEST", "m1", manifest); err != nil {
		t.Fatal(err)
	}
	respEnv, err := protocol.ReadControl(sessA1.Conn)
	if err != nil || respEnv.Type != "TRANSFER_RESPONSE" {
		t.Fatalf("expected TRANSFER_RESPONSE, got %v (%v)", respEnv.Type, err)
	}

	tid16, _ := UUIDTo16(tid)
	fileCompleteCount := 0
	doneCh := make(chan error, 1)
	go func() {
		for {
			env, rErr := protocol.ReadControl(sessA1.Conn)
			if rErr != nil {
				doneCh <- rErr
				return
			}
			if env.Type == "FILE_COMPLETE" {
				fileCompleteCount++
				if fileCompleteCount == 5 {
					doneCh <- nil
					return
				}
			}
		}
	}()

	for i := 0; i < 5; i++ {
		fm := manifest.Files[i]
		raw, rErr := os.ReadFile(localMap[fm.FileID])
		if rErr != nil {
			t.Fatal(rErr)
		}
		payload, _ := EncodeChunkPayload(nil, tid16, fm.FileID, 0, raw)
		if wErr := protocol.WriteFrame(sessA1.Conn, protocol.Frame{
			Type:     protocol.FrameChunkData,
			StreamID: 1,
			Payload:  payload,
		}); wErr != nil {
			t.Fatal(wErr)
		}
	}

	if err := <-doneCh; err != nil {
		t.Fatalf("waiting for 5 FILE_COMPLETEs: %v", err)
	}

	// Snapshot transfers.json + transfers.json.wal BEFORE closing the connection
	// (closing the connection would let Receive() run its graceful pause Upsert).
	for _, suffix := range []string{"recv.json", "recv.json.wal"} {
		srcFile := filepath.Join(stateDir, suffix)
		if b, rErr := os.ReadFile(srcFile); rErr == nil {
			if wErr := os.WriteFile(filepath.Join(crashDir, suffix), b, 0o600); wErr != nil {
				t.Fatal(wErr)
			}
		}
	}
	_ = sessA1.Conn.Close()
	_ = sessB1.Conn.Close()
	<-recvErrCh
	_ = recvStore1.Close()

	// Reopen store from the crashed snapshot and verify all 5 published files survived in WAL.
	crashStorePath := filepath.Join(crashDir, "recv.json")
	recvStore2, err := LoadStore(crashStorePath)
	if err != nil {
		t.Fatalf("LoadStore after crash: %v", err)
	}
	defer func() { _ = recvStore2.Close() }()

	recAfterCrash, ok := recvStore2.Get(tid)
	if !ok {
		t.Fatal("missing transfer record after crash")
	}
	if recAfterCrash.State != StatePaused {
		t.Fatalf("expected StatePaused after crash, got %s", recAfterCrash.State)
	}
	if len(recAfterCrash.SavedFiles) != 5 {
		t.Fatalf("expected 5 SavedFiles recovered from WAL, got %d", len(recAfterCrash.SavedFiles))
	}

	// Resume over a fresh session and confirm remaining 3 files transfer with ZERO auto-renaming.
	c3, c4 := net.Pipe()
	defer func() { _ = c3.Close(); _ = c4.Close() }()
	infoA := security.LocalDeviceInfo{DeviceName: "SenderPC", DeviceType: "desktop", OS: "windows", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	infoB := security.LocalDeviceInfo{DeviceName: "ReceiverPhone", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	var sessB2 *security.PeerSession
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sessB2, _ = security.HandshakeResponder(c4, idB, infoB, security.NewReplayCache(), 5*time.Second)
	}()
	sessA2, err := security.HandshakeInitiator(c3, idA, infoA, idB.DeviceID, []string{"tls_exporter_v1"}, 5*time.Second)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}

	sendStore2, _ := LoadStore(filepath.Join(crashDir, "send.json"))
	sendEng2 := NewEngine(idA.DeviceID, sendStore2, Callbacks{})
	recvEng2 := NewEngine(idB.DeviceID, recvStore2, Callbacks{})

	recvErr2 := make(chan error, 1)
	go func() {
		env, err := protocol.ReadControl(sessB2.Conn)
		if err != nil {
			recvErr2 <- err
			return
		}
		var req protocol.TransferRequestBody
		_ = unmarshalJSON(env.Body, &req)
		recvErr2 <- recvEng2.Receive(ctx, sessB2, req, dstDir, func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
			return ApprovalDecision{Accepted: true}, nil
		})
	}()

	if err := sendEng2.Send(ctx, sessA2, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	}); err != nil {
		t.Fatalf("resumed Send: %v", err)
	}
	if rErr := <-recvErr2; rErr != nil {
		t.Fatalf("resumed Receive: %v", rErr)
	}

	for i := 0; i < totalFiles; i++ {
		name := fmt.Sprintf("file-%02d.bin", i)
		dupName := fmt.Sprintf("file-%02d (1).bin", i)
		if _, err := os.Stat(filepath.Join(dstDir, dupName)); !os.IsNotExist(err) {
			t.Fatalf("unexpected auto-renamed duplicate %s after crash recovery", dupName)
		}
		got, err := os.ReadFile(filepath.Join(dstDir, name))
		if err != nil {
			t.Fatalf("missing %s after resume: %v", name, err)
		}
		sum := sha256.Sum256(got)
		if hex.EncodeToString(sum[:]) != manifest.Files[i].SHA256 {
			t.Fatalf("sha256 mismatch for %s", name)
		}
	}
}
