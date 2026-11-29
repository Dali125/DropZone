package protocol

import (
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	DefaultChunkSize = 256 * 1024
	MinChunkSize     = 64 * 1024
	MaxChunkSize     = 1024 * 1024
	MaxManifestFiles = 10000
	ChunkHeaderSize  = 60 // 16B transfer_id + 4B file_id + 4B chunk_index + 4B data_len + 32B chunk_sha256
)

type TransferOptions struct {
	AllowResume    bool   `json:"allow_resume"`
	ConflictPolicy string `json:"conflict_policy"` // "auto_rename"
}

type FileMetadata struct {
	FileID     uint32 `json:"file_id"`
	RelPath    string `json:"rel_path"`
	Size       int64  `json:"size"`
	MimeType   string `json:"mime_type"`
	SHA256     string `json:"sha256"`
	ChunkCount uint32 `json:"chunk_count"`
	MtimeMs    int64  `json:"mtime_ms"`
}

type TransferRequestBody struct {
	TransferID        string          `json:"transfer_id"`
	SenderDeviceID    string          `json:"sender_device_id"`
	RecipientDeviceID string          `json:"recipient_device_id"`
	ProtocolVersion   int             `json:"protocol_version"`
	ChunkSize         int             `json:"chunk_size"`
	TotalBytes        int64           `json:"total_bytes"`
	FileCount         int             `json:"file_count"`
	Options           TransferOptions `json:"options"`
	Files             []FileMetadata  `json:"files"`
}

type FileResumeState struct {
	FileID         uint32      `json:"file_id"`
	VerifiedRanges [][2]uint32 `json:"verified_ranges"`
}

type TransferResponseBody struct {
	TransferID  string            `json:"transfer_id"`
	Accepted    bool              `json:"accepted"`
	ErrorCode   ErrorCode         `json:"error_code,omitempty"`
	Message     string            `json:"message,omitempty"`
	ResumeState []FileResumeState `json:"resume_state,omitempty"`
}

type ChunkAckBody struct {
	TransferID  string      `json:"transfer_id"`
	FileID      uint32      `json:"file_id"`
	AckedRanges [][2]uint32 `json:"acked_ranges"`
}

type FileCompleteBody struct {
	TransferID string `json:"transfer_id"`
	FileID     uint32 `json:"file_id"`
	SavedName  string `json:"saved_name"`
}

type TransferControlAction string

const (
	ControlPause  TransferControlAction = "pause"
	ControlResume TransferControlAction = "resume"
	ControlCancel TransferControlAction = "cancel"
)

type TransferControlBody struct {
	TransferID string                `json:"transfer_id"`
	Action     TransferControlAction `json:"action"`
	Reason     string                `json:"reason,omitempty"`
}

type TransferCompleteBody struct {
	TransferID string `json:"transfer_id"`
	Success    bool   `json:"success"`
	Message    string `json:"message,omitempty"`
}

type KeyRotationBody struct {
	OldDeviceID string `json:"old_device_id"`
	NewSPKIB64  string `json:"new_spki_b64"`
	TimestampMs int64  `json:"timestamp_ms"`
	RotationSeq uint64 `json:"rotation_seq"`
	Signature   string `json:"signature"`
}

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizeRelativePath strictly validates and normalizes a manifest file path to forward-slash segments.
// It rejects absolute paths, drive prefixes, UNC paths, traversal segments, control chars, and Windows reserved names.
func SanitizeRelativePath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%s: empty rel_path", ErrInvalidManifest)
	}
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%s: null byte in rel_path", ErrInvalidManifest)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%s: control char in rel_path", ErrInvalidManifest)
		}
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", fmt.Errorf("%s: absolute rel_path %q", ErrInvalidManifest, raw)
	}
	if len(raw) >= 2 && raw[1] == ':' && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) {
		return "", fmt.Errorf("%s: drive prefix in rel_path %q", ErrInvalidManifest, raw)
	}

	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%s: invalid path segment in %q", ErrInvalidManifest, raw)
		}
		if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
			return "", fmt.Errorf("%s: trailing space/dot in segment %q", ErrInvalidManifest, seg)
		}
		if strings.ContainsAny(seg, `<>:"|?*`) {
			return "", fmt.Errorf("%s: illegal character in segment %q", ErrInvalidManifest, seg)
		}
		base := seg
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			base = base[:dot]
		}
		if _, reserved := windowsReservedNames[strings.ToUpper(base)]; reserved {
			return "", fmt.Errorf("%s: reserved filename %q", ErrInvalidManifest, seg)
		}
	}
	return strings.Join(parts, "/"), nil
}

// ValidateManifest validates structural integrity, path safety, chunk math, and hashes.
func ValidateManifest(req *TransferRequestBody, expectedSenderID, expectedRecipientID string) error {
	if req.TransferID == "" {
		return fmt.Errorf("%s: missing transfer_id", ErrInvalidManifest)
	}
	if expectedSenderID != "" && req.SenderDeviceID != expectedSenderID {
		return fmt.Errorf("%s: sender_device_id mismatch", ErrInvalidManifest)
	}
	if expectedRecipientID != "" && req.RecipientDeviceID != expectedRecipientID {
		return fmt.Errorf("%s: recipient_device_id mismatch", ErrInvalidManifest)
	}
	if req.ChunkSize < MinChunkSize || req.ChunkSize > MaxChunkSize {
		return fmt.Errorf("%s: invalid chunk_size %d", ErrInvalidManifest, req.ChunkSize)
	}
	if req.FileCount <= 0 || req.FileCount > MaxManifestFiles || req.FileCount != len(req.Files) {
		return fmt.Errorf("%s: invalid file_count %d (files=%d)", ErrInvalidManifest, req.FileCount, len(req.Files))
	}

	var sumBytes int64
	seenIDs := make(map[uint32]struct{}, len(req.Files))
	seenPaths := make(map[string]struct{}, len(req.Files))
	for i := range req.Files {
		f := &req.Files[i]
		if _, dup := seenIDs[f.FileID]; dup {
			return fmt.Errorf("%s: duplicate file_id %d", ErrInvalidManifest, f.FileID)
		}
		seenIDs[f.FileID] = struct{}{}

		cleanPath, err := SanitizeRelativePath(f.RelPath)
		if err != nil {
			return err
		}
		if _, dup := seenPaths[strings.ToLower(cleanPath)]; dup {
			return fmt.Errorf("%s: duplicate rel_path %q", ErrInvalidManifest, cleanPath)
		}
		seenPaths[strings.ToLower(cleanPath)] = struct{}{}
		f.RelPath = cleanPath

		if f.Size < 0 {
			return fmt.Errorf("%s: negative file size", ErrInvalidManifest)
		}
		sumBytes += f.Size
		expectedChunks := uint32(0)
		if f.Size > 0 {
			expectedChunks = uint32((f.Size + int64(req.ChunkSize) - 1) / int64(req.ChunkSize))
		}
		if f.ChunkCount != expectedChunks {
			return fmt.Errorf("%s: chunk_count mismatch for %s: got %d, want %d", ErrInvalidManifest, cleanPath, f.ChunkCount, expectedChunks)
		}
		if len(f.SHA256) != 64 {
			return fmt.Errorf("%s: invalid sha256 length for %s", ErrInvalidManifest, cleanPath)
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return fmt.Errorf("%s: non-hex sha256 for %s", ErrInvalidManifest, cleanPath)
		}
	}
	if sumBytes != req.TotalBytes {
		return fmt.Errorf("%s: total_bytes %d != sum %d", ErrInvalidManifest, req.TotalBytes, sumBytes)
	}
	return nil
}
