package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

const (
	// MagicBytes identifies DropZone binary frames ("DZ").
	MagicUint16 uint16 = 0x445A
	WireVersion uint8  = 0x01

	ProtocolMinVersion = 1
	ProtocolMaxVersion = 1

	DefaultPort     = 53319
	ALPN            = "dropzone/1"
	MDNSServiceType = "_dropzone._tcp.local."
	BLEServiceUUID  = "7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10"
	BLEGATTCharUUID = "7d2f0002-8c4b-4f3a-9e12-6b7a8c9d0e10"

	FrameHeaderSize = 16

	MaxControlPayloadSize = 1 * 1024 * 1024 // 1 MiB
	MaxChunkPayloadSize   = 4 * 1024 * 1024 // 4 MiB
	MaxKeepaliveSize      = 16
)

type FrameType uint8

const (
	FrameControl   FrameType = 0x01
	FrameChunkData FrameType = 0x02
	FrameKeepalive FrameType = 0x03
)

const (
	FlagAckRequired uint16 = 0x0001
)

// ErrorCode defines canonical typed protocol errors.
type ErrorCode string

const (
	ErrMalformedFrame       ErrorCode = "ERR_MALFORMED_FRAME"
	ErrUnsupportedVersion   ErrorCode = "ERR_UNSUPPORTED_VERSION"
	ErrAuthFailed           ErrorCode = "ERR_AUTH_FAILED"
	ErrRateLimited          ErrorCode = "ERR_RATE_LIMITED"
	ErrDeviceUnavailable    ErrorCode = "ERR_DEVICE_UNAVAILABLE"
	ErrRejectedByUser       ErrorCode = "ERR_REJECTED_BY_USER"
	ErrInsufficientStorage  ErrorCode = "ERR_INSUFFICIENT_STORAGE"
	ErrInvalidManifest      ErrorCode = "ERR_INVALID_MANIFEST"
	ErrFileAccess           ErrorCode = "ERR_FILE_ACCESS"
	ErrHashMismatch         ErrorCode = "ERR_HASH_MISMATCH"
	ErrTransferCancelled    ErrorCode = "ERR_TRANSFER_CANCELLED"
	ErrUnsupportedTransport ErrorCode = "ERR_UNSUPPORTED_TRANSPORT"
)

// Frame represents a single DropZone wire frame.
type Frame struct {
	Type     FrameType
	Flags    uint16
	StreamID uint32
	Payload  []byte
}

// WriteFrame serializes and writes a single 16-byte-header DropZone frame.
func WriteFrame(w io.Writer, f Frame) error {
	maxLen, err := maxPayloadForType(f.Type)
	if err != nil {
		return err
	}
	if len(f.Payload) > maxLen {
		return fmt.Errorf("protocol: payload length %d exceeds limit %d", len(f.Payload), maxLen)
	}

	var hdr [FrameHeaderSize]byte
	binary.BigEndian.PutUint16(hdr[0:2], MagicUint16)
	hdr[2] = WireVersion
	hdr[3] = uint8(f.Type)
	binary.BigEndian.PutUint16(hdr[4:6], f.Flags)
	binary.BigEndian.PutUint32(hdr[6:10], f.StreamID)
	binary.BigEndian.PutUint32(hdr[10:14], uint32(len(f.Payload)))
	binary.BigEndian.PutUint16(hdr[14:16], 0)

	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return err
		}
	}
	return nil
}

// payloadPool recycles chunk payload buffers on the receive hot path. Small
// control frames use exact-size allocations instead so a single control frame
// does not pin a chunk-sized buffer.
const payloadPoolThreshold = 64 << 10

var payloadPool = sync.Pool{
	New: func() any { return make([]byte, 0, DefaultChunkSize+ChunkHeaderSize) },
}

// ReleaseFramePayload returns a frame's payload buffer to the internal pool.
// The Frame must not be used afterwards.
func ReleaseFramePayload(f Frame) {
	if cap(f.Payload) >= payloadPoolThreshold {
		payloadPool.Put(f.Payload[:0])
	}
}

// ReadFrame reads and validates a single DropZone wire frame without unbounded allocation.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [FrameHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	magic := binary.BigEndian.Uint16(hdr[0:2])
	if magic != MagicUint16 {
		return Frame{}, fmt.Errorf("%s: invalid magic 0x%04x", ErrMalformedFrame, magic)
	}
	if hdr[2] != WireVersion {
		return Frame{}, fmt.Errorf("%s: unsupported wire version %d", ErrUnsupportedVersion, hdr[2])
	}
	ft := FrameType(hdr[3])
	maxLen, err := maxPayloadForType(ft)
	if err != nil {
		return Frame{}, err
	}
	flags := binary.BigEndian.Uint16(hdr[4:6])
	streamID := binary.BigEndian.Uint32(hdr[6:10])
	length := binary.BigEndian.Uint32(hdr[10:14])
	if int(length) > maxLen {
		return Frame{}, fmt.Errorf("%s: payload length %d exceeds max %d", ErrMalformedFrame, length, maxLen)
	}

	var payload []byte
	if length > 0 {
		if int(length) >= payloadPoolThreshold {
			buf := payloadPool.Get().([]byte)
			if cap(buf) < int(length) {
				buf = make([]byte, length)
			} else {
				buf = buf[:length]
			}
			if _, err := io.ReadFull(r, buf); err != nil {
				payloadPool.Put(buf[:0])
				return Frame{}, err
			}
			payload = buf
		} else {
			payload = make([]byte, length)
			if _, err := io.ReadFull(r, payload); err != nil {
				return Frame{}, err
			}
		}
	}
	return Frame{
		Type:     ft,
		Flags:    flags,
		StreamID: streamID,
		Payload:  payload,
	}, nil
}

func maxPayloadForType(ft FrameType) (int, error) {
	switch ft {
	case FrameControl:
		return MaxControlPayloadSize, nil
	case FrameChunkData:
		return MaxChunkPayloadSize, nil
	case FrameKeepalive:
		return MaxKeepaliveSize, nil
	default:
		return 0, fmt.Errorf("%s: unknown frame type 0x%02x", ErrMalformedFrame, uint8(ft))
	}
}

// Envelope wraps all CONTROL JSON payloads.
type Envelope struct {
	Type        string          `json:"type"`
	MsgID       string          `json:"msg_id"`
	TimestampMs int64           `json:"timestamp_ms"`
	Body        json.RawMessage `json:"body"`
}

// HelloBody is sent by the initiator immediately after TLS 1.3 handshake.
type HelloBody struct {
	MinVersion   int      `json:"min_version"`
	MaxVersion   int      `json:"max_version"`
	DeviceID     string   `json:"device_id"`
	DeviceName   string   `json:"device_name"`
	DeviceType   string   `json:"device_type"`
	OS           string   `json:"os"`
	Capabilities []string `json:"capabilities"`
	Nonce        string   `json:"nonce"`
	TLSBinding   string   `json:"tls_binding"`
}

// HelloAckBody is returned by the responder to finalize version and capability negotiation.
type HelloAckBody struct {
	SelectedVersion int      `json:"selected_version"`
	DeviceID        string   `json:"device_id"`
	DeviceName      string   `json:"device_name"`
	DeviceType      string   `json:"device_type"`
	OS              string   `json:"os"`
	Capabilities    []string `json:"capabilities"`
	Nonce           string   `json:"nonce"`
	TLSBinding      string   `json:"tls_binding"`
	Status          string   `json:"status"`
}

// ErrorBody carries a typed protocol error.
type ErrorBody struct {
	Code       ErrorCode `json:"code"`
	Message    string    `json:"message"`
	TransferID string    `json:"transfer_id,omitempty"`
	Fatal      bool      `json:"fatal"`
}

// WriteControl marshals an Envelope and writes it on StreamID 0.
func WriteControl(w io.Writer, msgType string, msgID string, body any) error {
	rawBody, err := json.Marshal(body)
	if err != nil {
		return err
	}
	env := Envelope{
		Type:        msgType,
		MsgID:       msgID,
		TimestampMs: time.Now().UnixMilli(),
		Body:        rawBody,
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return WriteFrame(w, Frame{
		Type:     FrameControl,
		StreamID: 0,
		Payload:  payload,
	})
}

// ReadControl reads the next FrameControl envelope (ignoring keepalives if encountered).
func ReadControl(r io.Reader) (Envelope, error) {
	for {
		f, err := ReadFrame(r)
		if err != nil {
			return Envelope{}, err
		}
		if f.Type == FrameKeepalive {
			continue
		}
		if f.Type != FrameControl {
			return Envelope{}, errors.New("protocol: expected CONTROL frame")
		}
		var env Envelope
		if err := json.Unmarshal(f.Payload, &env); err != nil {
			return Envelope{}, fmt.Errorf("%s: invalid JSON envelope: %w", ErrMalformedFrame, err)
		}
		return env, nil
	}
}

// NegotiateVersion computes the mutually supported protocol version or returns an error.
func NegotiateVersion(initMin, initMax, respMin, respMax int) (int, error) {
	selected := initMax
	if respMax < selected {
		selected = respMax
	}
	if selected < initMin || selected < respMin {
		return 0, fmt.Errorf("%s: initiator [%d..%d] incompatible with responder [%d..%d]",
			ErrUnsupportedVersion, initMin, initMax, respMin, respMax)
	}
	return selected, nil
}

// IntersectCapabilities returns capabilities supported by both peers in deterministic order.
func IntersectCapabilities(a, b []string) []string {
	set := make(map[string]struct{}, len(b))
	for _, capName := range b {
		set[capName] = struct{}{}
	}
	var out []string
	seen := make(map[string]struct{}, len(a))
	for _, capName := range a {
		if _, ok := set[capName]; ok {
			if _, dup := seen[capName]; !dup {
				seen[capName] = struct{}{}
				out = append(out, capName)
			}
		}
	}
	return out
}
