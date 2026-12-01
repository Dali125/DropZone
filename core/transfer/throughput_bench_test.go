package transfer

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"dropzone/core/identity"
	"dropzone/core/protocol"
	"dropzone/core/security"
	"dropzone/core/transport"
)

// BenchmarkThroughput measures end-to-end engine throughput over a real TCP +
// TLS 1.3 connection on loopback. It exercises the full hot path: manifest
// hashing, chunk framing, per-chunk SHA-256, TLS, frame decoding, chunk
// verification, and positional disk writes.
//
// Sizes are controlled by DZ_BENCH_BYTES (default 100 MiB) and the chunk size
// by DZ_BENCH_CHUNK (default protocol.DefaultChunkSize). Example:
//
//	DZ_BENCH_BYTES=1073741824 go test -run '^$' -bench BenchmarkThroughput -benchtime=1x ./core/transfer
func BenchmarkThroughput(b *testing.B) {
	size := int64(100 * 1024 * 1024)
	if v := os.Getenv("DZ_BENCH_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			b.Fatalf("invalid DZ_BENCH_BYTES=%q", v)
		}
		size = n
	}
	chunk := protocol.DefaultChunkSize
	if v := os.Getenv("DZ_BENCH_CHUNK"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < protocol.MinChunkSize || n > protocol.MaxChunkSize {
			b.Fatalf("invalid DZ_BENCH_CHUNK=%q", v)
		}
		chunk = n
	}
	files := 1
	if v := os.Getenv("DZ_BENCH_FILES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			b.Fatalf("invalid DZ_BENCH_FILES=%q", v)
		}
		files = n
	}

	if v := os.Getenv("DZ_BENCH_WINDOW"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 256 {
			b.Fatalf("invalid DZ_BENCH_WINDOW=%q", v)
		}
		SlidingWindowSize = n
	}
	if v := os.Getenv("DZ_BENCH_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 32 {
			b.Fatalf("invalid DZ_BENCH_WORKERS=%q", v)
		}
		HashWorkers = n
	}
	if v := os.Getenv("DZ_BENCH_ACKBATCH"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 64 {
			b.Fatalf("invalid DZ_BENCH_ACKBATCH=%q", v)
		}
		AckBatchCount = n
	}

	b.ReportAllocs()
	runBenchTransfer(b, size, chunk, files)
}

func runBenchTransfer(b *testing.B, totalSize int64, chunkSize, fileCount int) {
	b.Helper()
	base := b.TempDir()
	srcDir := filepath.Join(base, "src")
	dstDir := filepath.Join(base, "dst")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{srcDir, dstDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			b.Fatal(err)
		}
	}

	paths := make([]string, 0, fileCount)
	perFile := totalSize / int64(fileCount)
	if perFile < 1 {
		perFile = 1
	}
	for i := 0; i < fileCount; i++ {
		p := filepath.Join(srcDir, fmt.Sprintf("payload-%04d.bin", i))
		writeBenchFile(b, p, perFile)
		paths = append(paths, p)
	}

	idA, err := identity.LoadOrCreate("", "BenchSender")
	if err != nil {
		b.Fatal(err)
	}
	idB, err := identity.LoadOrCreate("", "BenchReceiver")
	if err != nil {
		b.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer ln.Close()

	infoA := security.LocalDeviceInfo{DeviceName: "BenchSender", DeviceType: "desktop", OS: "linux", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}
	infoB := security.LocalDeviceInfo{DeviceName: "BenchReceiver", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "tls_exporter_v1"}}

	var wg sync.WaitGroup
	var sessB *security.PeerSession
	var errB error
	wg.Add(1)
	go func() {
		defer wg.Done()
		c, e := ln.Accept()
		if e != nil {
			errB = e
			return
		}
		transport.TuneTCPConn(c)
		sessB, errB = security.HandshakeResponder(c, idB, infoB, security.NewReplayCache(), 5*time.Second)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	transport.TuneTCPConn(c)
	sessA, errA := security.HandshakeInitiator(c, idA, infoA, idB.DeviceID, []string{"tls_exporter_v1"}, 5*time.Second)
	wg.Wait()
	if errA != nil || errB != nil {
		b.Fatalf("handshake failed: A=%v B=%v", errA, errB)
	}
	defer sessA.Conn.Close()
	defer sessB.Conn.Close()

	tid := "019376a0-8f12-7000-8000-0000000000ff"
	manifest, localMap, err := BuildManifest(tid, idA.DeviceID, idB.DeviceID, paths, chunkSize)
	if err != nil {
		b.Fatal(err)
	}

	sendStore, _ := LoadStore(filepath.Join(stateDir, "send.json"))
	recvStore, _ := LoadStore(filepath.Join(stateDir, "recv.json"))
	sendEng := NewEngine(idA.DeviceID, sendStore, Callbacks{})
	recvEng := NewEngine(idB.DeviceID, recvStore, Callbacks{})

	recvErr := make(chan error, 1)
	go func() {
		env, e := protocol.ReadControl(sessB.Conn)
		if e != nil {
			recvErr <- e
			return
		}
		var req protocol.TransferRequestBody
		if e := unmarshalJSON(env.Body, &req); e != nil {
			recvErr <- e
			return
		}
		recvErr <- recvEng.Receive(context.Background(), sessB, req, dstDir,
			func(context.Context, protocol.TransferRequestBody, *security.PeerSession) (ApprovalDecision, error) {
				return ApprovalDecision{Accepted: true}, nil
			})
	}()

	start := time.Now()
	err = sendEng.Send(context.Background(), sessA, PersistedTransfer{
		TransferID:     tid,
		PeerDeviceID:   idB.DeviceID,
		PeerName:       sessA.PeerName,
		Manifest:       manifest,
		LocalFilePaths: localMap,
	})
	if err != nil {
		b.Fatalf("Send: %v", err)
	}
	if rErr := <-recvErr; rErr != nil {
		b.Fatalf("Receive: %v", rErr)
	}
	elapsed := time.Since(start)

	actual := int64(0)
	for _, p := range paths {
		st, e := os.Stat(filepath.Join(dstDir, filepath.Base(p)))
		if e != nil {
			b.Fatalf("received file missing: %v", e)
		}
		actual += st.Size()
	}
	if actual != perFile*int64(fileCount) {
		b.Fatalf("received %d bytes, want %d", actual, perFile*int64(fileCount))
	}

	mb := float64(actual) / (1024 * 1024)
	b.ReportMetric(mb/elapsed.Seconds(), "MB/s")
	b.ReportMetric(float64(actual)/(elapsed.Seconds()*1e6), "MBs_decimal/s")
	b.Logf("bytes=%d chunk=%d files=%d elapsed=%s throughput=%.1f MiB/s", actual, chunkSize, fileCount, elapsed, mb/elapsed.Seconds())
}

func writeBenchFile(b *testing.B, path string, size int64) {
	b.Helper()
	f, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	const block = 1 << 20
	buf := make([]byte, block)
	for i := range buf {
		buf[i] = byte(i * 31)
	}
	for written := int64(0); written < size; {
		n := int64(len(buf))
		if remaining := size - written; remaining < n {
			n = remaining
		}
		if _, err := f.Write(buf[:n]); err != nil {
			b.Fatal(err)
		}
		written += n
	}
}
