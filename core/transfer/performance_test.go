package transfer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"dropzone/core/protocol"
)

func TestWindowControllerHysteresis(t *testing.T) {
	w := newWindowController(8)
	if w.current != 8 {
		t.Fatalf("initial window = %d, want 8", w.current)
	}

	base := time.Now()
	// Small fluctuations must not change the window.
	for i := 1; i <= 4; i++ {
		w.observe(base.Add(time.Duration(i)*3*time.Second), int64(i)*1000)
	}
	if w.current != 8 {
		t.Fatalf("window changed on noisy samples: %d", w.current)
	}

	// Repeated, significant improvements may grow the window once, then a
	// cooldown prevents further changes on the next sample.
	now := base.Add(20 * time.Second)
	w.observe(now, 40000)
	w.observe(now.Add(3*time.Second), 80000)
	if w.current != 9 {
		t.Fatalf("window after two improvements = %d, want 9", w.current)
	}
	w.observe(now.Add(6*time.Second), 160000)
	if w.current != 9 {
		t.Fatalf("cooldown ignored: window = %d, want 9", w.current)
	}

	// Sustained degradation shrinks it back (rates ~1000 B/s vs ~13333 before).
	now = now.Add(30 * time.Second)
	w.observe(now, 190000)
	w.observe(now.Add(3*time.Second), 193000)
	if w.current != 8 {
		t.Fatalf("window after degradation = %d, want 8", w.current)
	}
}

func TestWindowControllerBounds(t *testing.T) {
	w := newWindowController(1000)
	if w.current != MaxSlidingWindowSize {
		t.Fatalf("window not clamped to max: %d", w.current)
	}
	w = newWindowController(1)
	if w.current != MinSlidingWindowSize {
		t.Fatalf("window not clamped to min: %d", w.current)
	}
}

func TestStoreWALReplayAndCompaction(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "transfers.json")
	walPath := storePath + ".wal"

	s, err := LoadStore(storePath)
	if err != nil {
		t.Fatal(err)
	}

	tid := "019376a0-8f12-7000-8000-000000000099"
	if err := s.Upsert(PersistedTransfer{
		TransferID: tid,
		Direction:  DirectionReceive,
		State:      StateTransferring,
		Manifest: protocol.TransferRequestBody{
			TransferID: tid,
			ChunkSize:  protocol.MinChunkSize,
			TotalBytes: 3 * protocol.MinChunkSize,
			FileCount:  3,
		},
		TempPaths: map[uint32]string{
			1: "/tmp/p1",
			2: "/tmp/p2",
			3: "/tmp/p3",
		},
		VerifiedRanges: make(map[uint32][][2]uint32),
		SavedFiles:     make(map[uint32]string),
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.RecordChunksVerified(tid, map[uint32][][2]uint32{3: {{0, 0}}}, 65536); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFileSaved(tid, 1, "/dst/one.bin", 131072); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFileSaved(tid, 2, "/dst/two.bin", 196608); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate a torn trailing write in the WAL from an abrupt crash.
	f, err := os.OpenFile(walPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("expected WAL file on disk: %v", err)
	}
	if _, err := f.WriteString(`{"seq":999,"op":"file_saved","tid":"trun`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	s2, err := LoadStore(storePath)
	if err != nil {
		t.Fatalf("LoadStore with torn WAL line: %v", err)
	}
	rec, ok := s2.Get(tid)
	if !ok {
		t.Fatal("missing transfer after WAL replay")
	}
	if rec.State != StatePaused {
		t.Fatalf("expected StatePaused, got %s", rec.State)
	}
	if rec.SavedFiles[1] != "/dst/one.bin" || rec.SavedFiles[2] != "/dst/two.bin" {
		t.Fatalf("unexpected SavedFiles after WAL replay: %+v", rec.SavedFiles)
	}
	if _, exists := rec.TempPaths[1]; exists {
		t.Fatal("expected TempPaths[1] to be cleared by WAL replay")
	}
	if len(rec.VerifiedRanges[3]) != 1 || rec.VerifiedRanges[3][0] != [2]uint32{0, 0} {
		t.Fatalf("expected VerifiedRanges[3] from WAL, got %+v", rec.VerifiedRanges[3])
	}

	// Upsert compacts transfers.json and deletes the WAL.
	if err := s2.Upsert(rec); err != nil {
		t.Fatal(err)
	}
	_ = s2.Close()
	if _, err := os.Stat(walPath); !os.IsNotExist(err) {
		t.Fatalf("expected WAL to be removed after compaction, got err=%v", err)
	}
}
