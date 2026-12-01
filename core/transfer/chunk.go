package transfer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"dropzone/core/protocol"
)

// ChunkFrame holds a decoded CHUNK_DATA payload.
type ChunkFrame struct {
	TransferID  [16]byte
	FileID      uint32
	ChunkIndex  uint32
	Data        []byte
	ChunkSHA256 [32]byte
}

// EncodeChunkPayload packs the 60-byte CHUNK_DATA header followed by raw chunk bytes into dst (reused buffer if large enough).
func EncodeChunkPayload(dst []byte, transferID [16]byte, fileID, chunkIndex uint32, data []byte) ([]byte, [32]byte) {
	need := protocol.ChunkHeaderSize + len(data)
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}

	sum := sha256.Sum256(data)
	copy(dst[0:16], transferID[:])
	binary.BigEndian.PutUint32(dst[16:20], fileID)
	binary.BigEndian.PutUint32(dst[20:24], chunkIndex)
	binary.BigEndian.PutUint32(dst[24:28], uint32(len(data)))
	copy(dst[28:60], sum[:])
	copy(dst[60:], data)
	return dst, sum
}

// DecodeChunkPayload parses and SHA-256 verifies a CHUNK_DATA payload.
func DecodeChunkPayload(payload []byte) (ChunkFrame, error) {
	if len(payload) < protocol.ChunkHeaderSize {
		return ChunkFrame{}, fmt.Errorf("%s: chunk payload too short (%d)", protocol.ErrMalformedFrame, len(payload))
	}
	var out ChunkFrame
	copy(out.TransferID[:], payload[0:16])
	out.FileID = binary.BigEndian.Uint32(payload[16:20])
	out.ChunkIndex = binary.BigEndian.Uint32(payload[20:24])
	dataLen := binary.BigEndian.Uint32(payload[24:28])
	copy(out.ChunkSHA256[:], payload[28:60])

	if int(dataLen) != len(payload)-protocol.ChunkHeaderSize {
		return ChunkFrame{}, fmt.Errorf("%s: chunk data_len mismatch (%d vs %d)", protocol.ErrMalformedFrame, dataLen, len(payload)-protocol.ChunkHeaderSize)
	}
	out.Data = payload[protocol.ChunkHeaderSize:]
	actual := sha256.Sum256(out.Data)
	if actual != out.ChunkSHA256 {
		return ChunkFrame{}, fmt.Errorf("%s: chunk %d sha256 mismatch", protocol.ErrHashMismatch, out.ChunkIndex)
	}
	return out, nil
}

// UUIDTo16 parses a canonical 32-hex-digit UUID string (with or without dashes).
func UUIDTo16(id string) ([16]byte, error) {
	var out [16]byte
	clean := strings.ReplaceAll(id, "-", "")
	if len(clean) != 32 {
		return out, fmt.Errorf("invalid uuid %q", id)
	}
	b, err := hex.DecodeString(clean)
	if err != nil || len(b) != 16 {
		return out, fmt.Errorf("invalid uuid hex %q", id)
	}
	copy(out[:], b)
	return out, nil
}

// UUIDFrom16 formats 16 bytes into standard lowercase hyphenated UUID notation.
func UUIDFrom16(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// ChunkBitmap tracks verified chunks compactly in memory and exports RLE ranges.
type ChunkBitmap struct {
	total uint32
	bits  []uint64
	count uint32
}

func NewChunkBitmap(totalChunks uint32) *ChunkBitmap {
	words := (int(totalChunks) + 63) / 64
	return &ChunkBitmap{
		total: totalChunks,
		bits:  make([]uint64, words),
	}
}

func (cb *ChunkBitmap) Mark(idx uint32) error {
	if idx >= cb.total {
		return errors.New("chunk index out of range")
	}
	w, b := idx/64, idx%64
	mask := uint64(1) << b
	if cb.bits[w]&mask == 0 {
		cb.bits[w] |= mask
		cb.count++
	}
	return nil
}

func (cb *ChunkBitmap) Has(idx uint32) bool {
	if idx >= cb.total {
		return false
	}
	return (cb.bits[idx/64] & (uint64(1) << (idx % 64))) != 0
}

func (cb *ChunkBitmap) VerifiedCount() uint32 {
	return cb.count
}

func (cb *ChunkBitmap) Complete() bool {
	return cb.count == cb.total
}

// MarkAll marks every chunk [0, total) as verified in O(total/64) time.
func (cb *ChunkBitmap) MarkAll() {
	if cb.total == 0 {
		return
	}
	fullWords := cb.total / 64
	for i := uint32(0); i < fullWords; i++ {
		cb.bits[i] = ^uint64(0)
	}
	if rem := cb.total % 64; rem > 0 {
		cb.bits[fullWords] = (uint64(1) << rem) - 1
	}
	cb.count = cb.total
}

func (cb *ChunkBitmap) ApplyRanges(ranges [][2]uint32) {
	for _, r := range ranges {
		start, end := r[0], r[1]
		if end >= cb.total {
			if cb.total == 0 {
				continue
			}
			end = cb.total - 1
		}
		for idx := start; idx <= end; idx++ {
			_ = cb.Mark(idx)
		}
	}
}

func (cb *ChunkBitmap) ToRanges() [][2]uint32 {
	var ranges [][2]uint32
	inRun := false
	var runStart uint32
	for i := uint32(0); i < cb.total; i++ {
		if cb.Has(i) {
			if !inRun {
				inRun = true
				runStart = i
			}
		} else if inRun {
			ranges = append(ranges, [2]uint32{runStart, i - 1})
			inRun = false
		}
	}
	if inRun {
		ranges = append(ranges, [2]uint32{runStart, cb.total - 1})
	}
	return ranges
}
