package transfer

import (
	"encoding/json"
	"errors"
	"fmt"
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

// Store atomically persists active, paused, and historical transfers.
type Store struct {
	mu      sync.RWMutex
	path    string
	records map[string]PersistedTransfer
}

func LoadStore(path string) (*Store, error) {
	s := &Store{
		path:    path,
		records: make(map[string]PersistedTransfer),
	}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transfer store: read %s: %w", path, err)
	}
	var list []PersistedTransfer
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("transfer store: parse %s: %w", path, err)
	}
	for _, rec := range list {
		// Any transfer left mid-flight when daemon died becomes resumable "paused".
		if rec.State == StateTransferring || rec.State == StateConnecting {
			rec.State = StatePaused
		}
		if rec.State == StatePendingApproval {
			rec.State = StateFailed
			rec.ErrorCode = protocol.ErrDeviceUnavailable
			rec.ErrorMessage = "Interrupted before approval"
		}
		s.records[rec.TransferID] = rec
	}
	return s, nil
}

func (s *Store) Upsert(rec PersistedTransfer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.CreatedAt.IsZero() {
		if old, ok := s.records[rec.TransferID]; ok && !old.CreatedAt.IsZero() {
			rec.CreatedAt = old.CreatedAt
		} else {
			rec.CreatedAt = time.Now().UTC()
		}
	}
	rec.UpdatedAt = time.Now().UTC()
	s.records[rec.TransferID] = rec
	return s.saveLocked()
}

func (s *Store) Get(transferID string) (PersistedTransfer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.records[transferID]
	return rec, ok
}

func (s *Store) List(includeCompleted bool) []PersistedTransfer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PersistedTransfer, 0, len(s.records))
	for _, rec := range s.records {
		if !includeCompleted && rec.IsTerminal() {
			continue
		}
		out = append(out, rec)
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
	return os.Rename(tmp, s.path)
}
