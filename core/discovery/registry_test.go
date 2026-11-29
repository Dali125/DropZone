package discovery

import (
	"encoding/base64"
	"net"
	"testing"
	"time"
)

func TestBLEPayloadRoundTrip(t *testing.T) {
	in := BLEPayload{
		ProtoVersion: 1,
		Flags:        BLEFlagDiscoverable | BLEFlagTCPListening,
		DeviceType:   DeviceTypePhone,
		OS:           OSTypeAndroid,
		DeviceIDTag:  [4]byte{0xDE, 0xAD, 0xBE, 0xEF},
	}
	raw := in.Encode()
	out, err := DecodeBLEPayload(raw[:])
	if err != nil {
		t.Fatalf("DecodeBLEPayload: %v", err)
	}
	if out != in {
		t.Fatalf("got %+v, want %+v", out, in)
	}
}

func TestRegistryDeduplicatesBLEAndMDNS(t *testing.T) {
	reg := NewRegistry("local-id-123")
	now := time.Unix(1_700_000_000, 0)
	reg.nowFn = func() time.Time { return now }

	rawDigest := [32]byte{0x11, 0x22, 0x33, 0x44, 0x55}
	peerID := base64.RawURLEncoding.EncodeToString(rawDigest[:])
	tag := [4]byte{0x11, 0x22, 0x33, 0x44}

	// 1. BLE sighting arrives first
	reg.UpsertBLE(BLESighting{
		BLEAddress: "AA:BB:CC:DD:EE:FF",
		RSSI:       -55,
		Payload: BLEPayload{
			ProtoVersion: 1,
			Flags:        BLEFlagDiscoverable,
			DeviceType:   DeviceTypePhone,
			OS:           OSTypeAndroid,
			DeviceIDTag:  tag,
		},
	})

	peers := reg.List()
	if len(peers) != 1 || peers[0].State != StateDiscovering {
		t.Fatalf("expected 1 discovering BLE peer, got %+v", peers)
	}

	// 2. mDNS sighting arrives for the same device -> must merge into 1 card!
	reg.UpsertMDNS(MDNSSighting{
		DeviceID:     peerID,
		Name:         "Pixel 7 Pro",
		DeviceType:   "phone",
		OS:           "android",
		Fingerprint:  "1122-3344-5500-0000",
		MinVersion:   1,
		MaxVersion:   1,
		Capabilities: []string{"tcp_v1"},
		Port:         53319,
		IPs:          []net.IP{net.ParseIP("192.168.1.42")},
	})

	peers = reg.List()
	if len(peers) != 1 {
		t.Fatalf("expected deduplicated 1 peer, got %d: %+v", len(peers), peers)
	}
	p := peers[0]
	if p.DeviceID != peerID || p.State != StateAvailable || len(p.Sources) != 2 {
		t.Fatalf("unexpected merged peer: %+v", p)
	}

	// 3. mDNS goodbye while BLE is still fresh -> downgrades to DISCOVERING with BLE only
	reg.MarkMDNSGoodbye(peerID)
	peers = reg.List()
	if len(peers) != 1 || peers[0].State != StateDiscovering || len(peers[0].Sources) != 1 {
		t.Fatalf("expected BLE-only downgrade after mDNS goodbye, got %+v", peers)
	}

	// 4. BLE expires after 30s -> device removed
	now = now.Add(31 * time.Second)
	reg.Sweep()
	if len(reg.List()) != 0 {
		t.Fatalf("expected 0 peers after TTL expiry, got %+v", reg.List())
	}
}
