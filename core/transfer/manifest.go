package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"dropzone/core/protocol"
)

const DiskSpaceSafetyMarginBytes = 64 * 1024 * 1024 // 64 MiB

// BuildManifest streams files/folders on disk (bounded 256 KiB RAM) to build a validated TransferRequestBody
// and returns a file_id -> local filesystem path map for streaming transmission.
func BuildManifest(transferID, senderID, recipientID string, inputPaths []string, chunkSize int) (protocol.TransferRequestBody, map[uint32]string, error) {
	if len(inputPaths) == 0 {
		return protocol.TransferRequestBody{}, nil, errors.New("transfer: no input paths specified")
	}
	if chunkSize == 0 {
		chunkSize = protocol.DefaultChunkSize
	}
	if chunkSize < protocol.MinChunkSize || chunkSize > protocol.MaxChunkSize {
		return protocol.TransferRequestBody{}, nil, fmt.Errorf("transfer: invalid chunk size %d", chunkSize)
	}

	req := protocol.TransferRequestBody{
		TransferID:        transferID,
		SenderDeviceID:    senderID,
		RecipientDeviceID: recipientID,
		ProtocolVersion:   protocol.ProtocolMaxVersion,
		ChunkSize:         chunkSize,
		Options: protocol.TransferOptions{
			AllowResume:    true,
			ConflictPolicy: "auto_rename",
		},
	}
	localMap := make(map[uint32]string)
	hashBuf := make([]byte, protocol.DefaultChunkSize)
	var nextID uint32 = 1

	addFile := func(absPath, relPath string, info fs.FileInfo) error {
		if len(req.Files) >= protocol.MaxManifestFiles {
			return fmt.Errorf("%s: exceeds max %d files", protocol.ErrInvalidManifest, protocol.MaxManifestFiles)
		}
		cleanRel, err := protocol.SanitizeRelativePath(relPath)
		if err != nil {
			return err
		}
		digest, err := streamFileSHA256(absPath, hashBuf)
		if err != nil {
			return fmt.Errorf("%s: hash %s: %w", protocol.ErrFileAccess, absPath, err)
		}
		size := info.Size()
		var chunkCount uint32
		if size > 0 {
			chunkCount = uint32((size + int64(chunkSize) - 1) / int64(chunkSize))
		}
		mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(absPath)))
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		fid := nextID
		nextID++

		req.Files = append(req.Files, protocol.FileMetadata{
			FileID:     fid,
			RelPath:    cleanRel,
			Size:       size,
			MimeType:   mimeType,
			SHA256:     digest,
			ChunkCount: chunkCount,
			MtimeMs:    info.ModTime().UnixMilli(),
		})
		req.TotalBytes += size
		localMap[fid] = absPath
		return nil
	}

	for _, rawPath := range inputPaths {
		abs, err := filepath.Abs(rawPath)
		if err != nil {
			return protocol.TransferRequestBody{}, nil, fmt.Errorf("%s: resolve %q: %w", protocol.ErrFileAccess, rawPath, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return protocol.TransferRequestBody{}, nil, fmt.Errorf("%s: stat %q: %w", protocol.ErrFileAccess, abs, err)
		}
		if !info.IsDir() {
			if err := addFile(abs, filepath.Base(abs), info); err != nil {
				return protocol.TransferRequestBody{}, nil, err
			}
			continue
		}

		rootParent := filepath.Dir(abs)
		err = filepath.WalkDir(abs, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil // Never follow arbitrary symlinks out of folder tree
			}
			if d.IsDir() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(rootParent, p)
			if err != nil {
				return err
			}
			return addFile(p, filepath.ToSlash(rel), fi)
		})
		if err != nil {
			return protocol.TransferRequestBody{}, nil, fmt.Errorf("%s: walk %q: %w", protocol.ErrFileAccess, abs, err)
		}
	}

	if len(req.Files) == 0 {
		return protocol.TransferRequestBody{}, nil, fmt.Errorf("%s: selected folders contain no files", protocol.ErrInvalidManifest)
	}
	req.FileCount = len(req.Files)
	return req, localMap, nil
}

// streamFileSHA256 computes a file's SHA-256 digest using only buf (bounded memory).
func streamFileSHA256(path string, buf []byte) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ResolveDestinationPath verifies relPath stays strictly inside baseDir and resolves duplicate filenames.
func ResolveDestinationPath(baseDir, relPath string) (string, error) {
	cleanRel, err := protocol.SanitizeRelativePath(relPath)
	if err != nil {
		return "", err
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(baseAbs, filepath.FromSlash(cleanRel))
	relCheck, err := filepath.Rel(baseAbs, candidate)
	if err != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("%s: path escapes download directory", protocol.ErrInvalidManifest)
	}

	dir := filepath.Dir(candidate)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}

	ext := filepath.Ext(candidate)
	stem := strings.TrimSuffix(filepath.Base(candidate), ext)
	for i := 1; i <= 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Lstat(next); errors.Is(err, os.ErrNotExist) {
			return next, nil
		}
	}
	return "", fmt.Errorf("%s: too many duplicate files for %s", protocol.ErrFileAccess, cleanRel)
}
