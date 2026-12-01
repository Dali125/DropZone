package protocol

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestFrameRoundTripWithPayloadPool(t *testing.T) {
	var buf bytes.Buffer
	want := bytes.Repeat([]byte{0x5A, 0xA5}, 700000)
	if err := WriteFrame(&buf, Frame{Type: FrameChunkData, StreamID: 1, Payload: want}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	for i := 0; i < 3; i++ {
		got, err := ReadFrame(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Payload, want) {
			t.Fatalf("payload mismatch on pooled read %d", i)
		}
		ReleaseFramePayload(got)
	}
}

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Frame{
		Type:     FrameControl,
		Flags:    FlagAckRequired,
		StreamID: 42,
		Payload:  []byte(`{"type":"HELLO"}`),
	}
	if err := WriteFrame(&buf, in); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	out, err := ReadFrame(&buf)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if out.Type != in.Type || out.Flags != in.Flags || out.StreamID != in.StreamID || !bytes.Equal(out.Payload, in.Payload) {
		t.Fatalf("frame mismatch: got %+v, want %+v", out, in)
	}
}

func TestReadFrameRejectsInvalidMagicAndOversized(t *testing.T) {
	var badMagic [FrameHeaderSize]byte
	binary.BigEndian.PutUint16(badMagic[0:2], 0x1234)
	badMagic[2] = WireVersion
	badMagic[3] = uint8(FrameControl)
	if _, err := ReadFrame(bytes.NewReader(badMagic[:])); err == nil || !strings.Contains(err.Error(), string(ErrMalformedFrame)) {
		t.Fatalf("expected ERR_MALFORMED_FRAME for bad magic, got %v", err)
	}

	var oversized [FrameHeaderSize]byte
	binary.BigEndian.PutUint16(oversized[0:2], MagicUint16)
	oversized[2] = WireVersion
	oversized[3] = uint8(FrameControl)
	binary.BigEndian.PutUint32(oversized[10:14], MaxControlPayloadSize+1)
	if _, err := ReadFrame(bytes.NewReader(oversized[:])); err == nil || !strings.Contains(err.Error(), string(ErrMalformedFrame)) {
		t.Fatalf("expected ERR_MALFORMED_FRAME for oversized payload, got %v", err)
	}
}

func TestNegotiateVersionAndCapabilities(t *testing.T) {
	v, err := NegotiateVersion(1, 3, 2, 4)
	if err != nil || v != 3 {
		t.Fatalf("expected version 3, got %d (%v)", v, err)
	}
	if _, err := NegotiateVersion(3, 4, 1, 2); err == nil {
		t.Fatal("expected incompatible version error")
	}

	caps := IntersectCapabilities([]string{"tcp_v1", "chunk_resume_v1", "tcp_v1"}, []string{"chunk_resume_v1", "quic_v1", "tcp_v1"})
	if len(caps) != 2 || caps[0] != "tcp_v1" || caps[1] != "chunk_resume_v1" {
		t.Fatalf("unexpected capabilities intersection: %v", caps)
	}
}
