package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"path/filepath"
	"testing"
)

func TestTrustStoreAndKeyRotation(t *testing.T) {
	dir := t.TempDir()
	ts, err := LoadTrustStore(filepath.Join(dir, "trust.json"))
	if err != nil {
		t.Fatal(err)
	}

	oldID, err := LoadOrCreate("", "OldPhone")
	if err != nil {
		t.Fatal(err)
	}
	oldSPKI, err := x509.MarshalPKIXPublicKey(&oldID.PrivateKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	if err := ts.AddOrUpdate(TrustedPeer{
		DeviceID:    oldID.DeviceID,
		DisplayName: "Pixel 7 Pro",
		DeviceType:  "phone",
		OS:          "android",
		Fingerprint: oldID.Fingerprint,
		AutoAccept:  false,
	}); err != nil {
		t.Fatal(err)
	}
	if ts.CanAutoAccept(oldID.DeviceID) {
		t.Fatal("auto-accept must default to false")
	}

	newPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	newSPKIB64, sigB64, err := SignKeyRotation(oldID, &newPriv.PublicKey, 1795900000000, 1)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := ts.VerifyAndRotate(oldID.DeviceID, oldSPKI, newSPKIB64, 1795900000000, 1, sigB64)
	if err != nil {
		t.Fatalf("VerifyAndRotate failed: %v", err)
	}
	if ts.IsTrusted(oldID.DeviceID) || !ts.IsTrusted(rotated.DeviceID) {
		t.Fatal("trust migration failed")
	}

	// Reload from disk and verify persistence
	ts2, err := LoadTrustStore(filepath.Join(dir, "trust.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !ts2.IsTrusted(rotated.DeviceID) {
		t.Fatal("reloaded trust store missing rotated peer")
	}
}
