package transfer

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"dropzone/core/protocol"
)

type TransferState string

const (
	StatePendingApproval TransferState = "pending_approval"
	StateConnecting      TransferState = "connecting"
	StateTransferring    TransferState = "transferring"
	StatePaused          TransferState = "paused"
	StateCompleted       TransferState = "completed"
	StateFailed          TransferState = "failed"
	StateCancelled       TransferState = "cancelled"
	StateDeclined        TransferState = "declined"
)

type Direction string

const (
	DirectionSend    Direction = "send"
	DirectionReceive Direction = "receive"
)

const walCompactionThreshold = 1024

// PersistedTransfer captures full resume & history state safely on disk.
type PersistedTransfer struct {
	TransferID       string                       `json:"transfer_id"`
	Direction        Direction                    `json:"direction"`
	PeerDeviceID     string                       `json:"peer_device_id"`
	PeerName         string                       `json:"peer_name"`
	PeerOS           string                       `json:"peer_os"`
	PeerFingerprint  string                       `json:"peer_fingerprint"`
	State            TransferState                `json:"state"`
	ErrorCode        protocol.ErrorCode           `json:"error_code,omitempty"`
	ErrorMessage     string                       `json:"error_message,omitempty"`
	Manifest         protocol.TransferRequestBody `json:"manifest"`
	LocalFilePaths   map[uint32]string            `json:"local_file_paths,omitempty"`
	DownloadDir      string                       `json:"download_dir,omitempty"`
	TempPaths        map[uint32]string            `json:"temp_paths,omitempty"`
	VerifiedRanges   map[uint32][][2]uint32       `json:"verified_ranges,omitempty"`
	SavedFiles       map[uint32]string            `json:"saved_files,omitempty"`
	BytesTransferred int64                        `json:"bytes_transferred"`
	WALSeq           uint64                       `json:"wal_seq,omitempty"`
	CreatedAt        time.Time                    `json:"created_at"`
	UpdatedAt        time.Time                    `json:"updated_at"`
}

func (pt PersistedTransfer) IsTerminal() bool {
	switch pt.State {
	case StateCompleted, StateCancelled, StateDeclined, StateFailed:
		return true
	default:
		return false
	}
}

func cloneTransferMaps(rec PersistedTransfer) PersistedTransfer {
	if rec.LocalFilePaths != nil {
		rec.LocalFilePaths = maps.Clone(rec.LocalFilePaths)
	}
	if rec.TempPaths != nil {
		rec.TempPaths = maps.Clone(rec.TempPaths)
	}
	if rec.SavedFiles != nil {
		rec.SavedFiles = maps.Clone(rec.SavedFiles)
	}
	if rec.VerifiedRanges != nil {
		cp := make(map[uint32][][2]uint32, len(rec.VerifiedRanges))
		for k, v := range rec.VerifiedRanges {
			if v != nil {
				s := make([][2]uint32, len(v))
				copy(s, v)
				cp[k] = s
			} else {
				cp[k] = nil
			}
		}
		rec.VerifiedRanges = cp
	}
	return rec
}

type walEntry struct {
	Seq         uint64                  `json:"seq"`
	Op          string                  `json:"op"`
	TransferID  string                  `json:"tid"`
	FileID      uint32                  `json:"fid,omitempty"`
	SavedPath   string                  `json:"path,omitempty"`
	Ranges      map[uint32][][2]uint32 `json:"ranges,omitempty"`
	Bytes       int64                   `json:"bytes"`
	TimestampMs int64                   `json:"ts"`
}

// Store atomically persists active, paused, and historical transfers, using an
// O(1) append-only write-ahead log for per-file and per-chunk checkpoints.
type Store struct {
	mu         sync.RWMutex
	path       string
	walPath    string
	walFile    *os.File
	walEntries int
	nextSeq    uint64
	records    map[string]PersistedTransfer
}

func LoadStore(path string) (*Store, error) {
	s := &Store{
		path:    path,
		nextSeq: 1,
		records: make(map[string]PersistedTransfer),
	}
	if path == "" {
		return s, nil
	}
	s.walPath = path + ".wal"

	var maxSeq uint64
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("transfer store: read %s: %w", path, err)
	}
	if err == nil && len(data) > 0 {
		var list []PersistedTransfer
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, fmt.Errorf("transfer store: parse %s: %w", path, err)
		}
		for _, rec := range list {
			if rec.WALSeq > maxSeq {
				maxSeq = rec.WALSeq
			}
			s.records[rec.TransferID] = rec
		}
	}

	if err := s.replayWALLocked(&maxSeq); err != nil {
		return nil, err
	}

	for id, rec := range s.records {
		// Any transfer left mid-flight when daemon died becomes resumable "paused".
		if rec.State == StateTransferring || rec.State == StateConnecting {
			rec.State = StatePaused
		}
		if rec.State == StatePendingApproval {
			rec.State = StateFailed
			rec.ErrorCode = protocol.ErrDeviceUnavailable
			rec.ErrorMessage = "Interrupted before approval"
		}
		s.records[id] = rec
	}
	s.nextSeq = maxSeq + 1
	return s, nil
}

func (s *Store) replayWALLocked(maxSeq *uint64) error {
	if s.walPath == "" {
		return nil
	}
	f, err := os.Open(s.walPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("transfer store: open wal %s: %w", s.walPath, err)
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var entry walEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			// Ignore a partial/corrupt trailing line left by an abrupt crash.
			continue
		}
		if entry.Seq > *maxSeq {
			*maxSeq = entry.Seq
		}
		rec, ok := s.records[entry.TransferID]
		if !ok || rec.IsTerminal() || entry.Seq <= rec.WALSeq {
			continue
		}
		switch entry.Op {
		case "file_saved":
			if rec.SavedFiles == nil {
				rec.SavedFiles = make(map[uint32]string)
			}
			rec.SavedFiles[entry.FileID] = entry.SavedPath
			delete(rec.TempPaths, entry.FileID)
			delete(rec.VerifiedRanges, entry.FileID)
		case "chunks":
			if rec.VerifiedRanges == nil {
				rec.VerifiedRanges = make(map[uint32][][2]uint32)
			}
			for fid, ranges := range entry.Ranges {
				rec.VerifiedRanges[fid] = ranges
			}
		default:
			continue
		}
		rec.WALSeq = entry.Seq
		rec.BytesTransferred = entry.Bytes
		if entry.TimestampMs > 0 {
			rec.UpdatedAt = time.UnixMilli(entry.TimestampMs).UTC()
		}
		s.records[entry.TransferID] = rec
		s.walEntries++
	}
	return scanner.Err()
}

// Close closes any open WAL file handle. Safe to call multiple times.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.walFile != nil {
		err := s.walFile.Close()
		s.walFile = nil
		return err
	}
	return nil
}

func (s *Store) Upsert(rec PersistedTransfer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored := cloneTransferMaps(rec)
	if stored.CreatedAt.IsZero() {
		if old, ok := s.records[stored.TransferID]; ok && !old.CreatedAt.IsZero() {
			stored.CreatedAt = old.CreatedAt
		} else {
			stored.CreatedAt = time.Now().UTC()
		}
	}
	stored.UpdatedAt = time.Now().UTC()
	stored.WALSeq = s.nextSeq
	s.nextSeq++
	s.records[stored.TransferID] = stored
	return s.saveLocked()
}

// RecordFileSaved persists a single finalized file in O(1) via the append-only WAL.
func (s *Store) RecordFileSaved(transferID string, fileID uint32, savedPath string, bytesTransferred int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[transferID]
	if !ok {
		return nil
	}
	if rec.SavedFiles == nil {
		rec.SavedFiles = make(map[uint32]string)
	}
	rec.SavedFiles[fileID] = savedPath
	delete(rec.TempPaths, fileID)
	delete(rec.VerifiedRanges, fileID)

	now := time.Now().UTC()
	seq := s.nextSeq
	s.nextSeq++
	rec.WALSeq = seq
	rec.BytesTransferred = bytesTransferred
	rec.UpdatedAt = now
	s.records[transferID] = rec

	return s.appendWALLocked(walEntry{
		Seq:         seq,
		Op:          "file_saved",
		TransferID:  transferID,
		FileID:      fileID,
		SavedPath:   savedPath,
		Bytes:       bytesTransferred,
		TimestampMs: now.UnixMilli(),
	})
}

// RecordChunksVerified persists verified chunk ranges for modified files in O(1) via the WAL.
func (s *Store) RecordChunksVerified(transferID string, dirtyRanges map[uint32][][2]uint32, bytesTransferred int64) error {
	if len(dirtyRanges) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[transferID]
	if !ok {
		return nil
	}
	if rec.VerifiedRanges == nil {
		rec.VerifiedRanges = make(map[uint32][][2]uint32, len(dirtyRanges))
	}
	for fid, ranges := range dirtyRanges {
		cp := make([][2]uint32, len(ranges))
		copy(cp, ranges)
		rec.VerifiedRanges[fid] = cp
	}

	now := time.Now().UTC()
	seq := s.nextSeq
	s.nextSeq++
	rec.WALSeq = seq
	rec.BytesTransferred = bytesTransferred
	rec.UpdatedAt = now
	s.records[transferID] = rec

	return s.appendWALLocked(walEntry{
		Seq:         seq,
		Op:          "chunks",
		TransferID:  transferID,
		Ranges:      dirtyRanges,
		Bytes:       bytesTransferred,
		TimestampMs: now.UnixMilli(),
	})
}

func (s *Store) appendWALLocked(entry walEntry) error {
	if s.walPath == "" {
		return nil
	}
	if s.walFile == nil {
		if err := os.MkdirAll(filepath.Dir(s.walPath), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(s.walPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		s.walFile = f
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := s.walFile.Write(line); err != nil {
		return err
	}
	s.walEntries++
	if s.walEntries >= walCompactionThreshold {
		return s.saveLocked()
	}
	return nil
}

func (s *Store) Get(transferID string) (PersistedTransfer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[transferID]
	if !ok {
		return PersistedTransfer{}, false
	}
	return cloneTransferMaps(rec), true
}

func (s *Store) List(includeCompleted bool) []PersistedTransfer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PersistedTransfer, 0, len(s.records))
	for _, rec := range s.records {
		if !includeCompleted && rec.IsTerminal() {
			continue
		}
		out = append(out, cloneTransferMaps(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func (s *Store) History(limit, offset int) []PersistedTransfer {
	all := s.List(true)
	var hist []PersistedTransfer
	for _, r := range all {
		if r.IsTerminal() {
			hist = append(hist, r)
		}
	}
	if offset >= len(hist) {
		return nil
	}
	if offset > 0 {
		hist = hist[offset:]
	}
	if limit > 0 && len(hist) > limit {
		hist = hist[:limit]
	}
	return hist
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	list := make([]PersistedTransfer, 0, len(s.records))
	for _, rec := range s.records {
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	if s.walFile != nil {
		_ = s.walFile.Close()
		s.walFile = nil
	}
	if s.walPath != "" {
		_ = os.Remove(s.walPath)
	}
	s.walEntries = 0
	return nil
}
