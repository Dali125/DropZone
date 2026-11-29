package security

import (
	"net"
	"strings"
	"testing"
	"time"

	"dropzone/core/identity"
	"dropzone/core/protocol"
)

func TestMutualTLS13HelloHandshakeAndReplayProtection(t *testing.T) {
	idA, err := identity.LoadOrCreate("", "DeviceA")
	if err != nil {
		t.Fatal(err)
	}
	idB, err := identity.LoadOrCreate("", "DeviceB")
	if err != nil {
		t.Fatal(err)
	}

	infoA := LocalDeviceInfo{DeviceName: "Pixel 7 Pro", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "hello_v1"}}
	infoB := LocalDeviceInfo{DeviceName: "Windows-PC", DeviceType: "desktop", OS: "windows", Capabilities: []string{"tcp_v1", "hello_v1"}}

	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()

	replay := NewReplayCache()
	errCh := make(chan error, 1)
	var respSess *PeerSession
	go func() {
		var rErr error
		respSess, rErr = HandshakeResponder(c2, idB, infoB, replay, 5*time.Second)
		errCh <- rErr
	}()

	initSess, err := HandshakeInitiator(c1, idA, infoA, idB.DeviceID, []string{"tls_exporter_v1"}, 5*time.Second)
	if err != nil {
		t.Fatalf("HandshakeInitiator: %v", err)
	}
	if rErr := <-errCh; rErr != nil {
		t.Fatalf("HandshakeResponder: %v", rErr)
	}

	if initSess.PeerDeviceID != idB.DeviceID || respSess.PeerDeviceID != idA.DeviceID {
		t.Fatalf("peer identity mismatch")
	}
	if initSess.SelectedVersion != 1 || len(initSess.Capabilities) != 2 {
		t.Fatalf("unexpected negotiation result: ver=%d caps=%v", initSess.SelectedVersion, initSess.Capabilities)
	}

	// Verify certsig fallback mode (used by Android API 26-37)
	c5, c6 := net.Pipe()
	defer func() { _ = c5.Close(); _ = c6.Close() }()
	infoAndroid := LocalDeviceInfo{DeviceName: "Pixel 7 Pro", DeviceType: "phone", OS: "android", Capabilities: []string{"tcp_v1", "hello_v1", "certsig_v1"}}
	errCh2 := make(chan error, 1)
	go func() {
		_, rErr := HandshakeResponder(c6, idB, infoB, replay, 5*time.Second)
		errCh2 <- rErr
	}()
	certSigSess, err := HandshakeInitiator(c5, idA, infoAndroid, idB.DeviceID, []string{"certsig_v1"}, 5*time.Second)
	if err != nil {
		t.Fatalf("HandshakeInitiator (certsig): %v", err)
	}
	if rErr := <-errCh2; rErr != nil {
		t.Fatalf("HandshakeResponder (certsig): %v", rErr)
	}
	if certSigSess.PeerDeviceID != idB.DeviceID {
		t.Fatalf("certsig peer id mismatch")
	}

	// Verify ReplayCache rejects reused nonce
	if !replay.CheckAndAdd("dev1", "nonce1", time.Now()) {
		t.Fatal("first nonce should succeed")
	}
	if replay.CheckAndAdd("dev1", "nonce1", time.Now()) {
		t.Fatal("replayed nonce should be rejected")
	}

	// Verify wrong expectedDeviceID fails authentication
	c3, c4 := net.Pipe()
	defer func() { _ = c3.Close(); _ = c4.Close() }()
	go func() {
		_, _ = HandshakeResponder(c4, idB, infoB, replay, 3*time.Second)
	}()
	_, err = HandshakeInitiator(c3, idA, infoA, idA.DeviceID, nil, 3*time.Second)
	if err == nil || !strings.Contains(err.Error(), string(protocol.ErrAuthFailed)) {
		t.Fatalf("expected ERR_AUTH_FAILED on wrong expectedDeviceID, got %v", err)
	}
}
