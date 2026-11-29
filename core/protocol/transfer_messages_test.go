package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestSanitizeRelativePathRejectsTraversalAndReservedNames(t *testing.T) {
	badPaths := []string{
		"",
		"/etc/passwd",
		`\Windows\win.ini`,
		`C:\Users\alice\file.txt`,
		`\\server\share\file.txt`,
		`../secret.txt`,
		`folder/../../secret.txt`,
		"bad\x00name.txt",
		"folder/CON.txt",
		"NUL",
		"folder/file. ",
		"folder/file.",
		"folder/bad:name.txt",
	}
	for _, p := range badPaths {
		if got, err := SanitizeRelativePath(p); err == nil {
			t.Fatalf("SanitizeRelativePath(%q) unexpectedly succeeded with %q", p, got)
		}
	}

	ok, err := SanitizeRelativePath(`Photos\2026\trip_01.jpg`)
	if err != nil || ok != "Photos/2026/trip_01.jpg" {
		t.Fatalf("expected Photos/2026/trip_01.jpg, got %q (%v)", ok, err)
	}
}

func TestValidateManifest(t *testing.T) {
	sum := sha256.Sum256([]byte("abc"))
	req := TransferRequestBody{
		TransferID:        "11111111-1111-1111-1111-111111111111",
		SenderDeviceID:    "sender",
		RecipientDeviceID: "recv",
		ProtocolVersion:   1,
		ChunkSize:         DefaultChunkSize,
		TotalBytes:        3,
		FileCount:         1,
		Files: []FileMetadata{
			{
				FileID:     1,
				RelPath:    "hello.txt",
				Size:       3,
				SHA256:     hex.EncodeToString(sum[:]),
				ChunkCount: 1,
			},
		},
	}
	if err := ValidateManifest(&req, "sender", "recv"); err != nil {
		t.Fatalf("expected valid manifest, got %v", err)
	}
	req.TotalBytes = 999
	if err := ValidateManifest(&req, "sender", "recv"); err == nil || !strings.Contains(err.Error(), string(ErrInvalidManifest)) {
		t.Fatalf("expected ERR_INVALID_MANIFEST on size mismatch, got %v", err)
	}
}
