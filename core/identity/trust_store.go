package identity

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// TrustedPeer stores a user-approved peer identity and optional auto-accept preference.
type TrustedPeer struct {
	DeviceID    string    `json:"device_id"`
	DisplayName string    `json:"display_name"`
	DeviceType  string    `json:"device_type"`
	OS          string    `json:"os"`
	Fingerprint string    `json:"fingerprint"`
	SPKIBase64  string    `json:"spki_base64,omitempty"`
	AutoAccept  bool      `json:"auto_accept"`
	RotationSeq uint64    `json:"rotation_seq"`
	TrustedAt   time.Time `json:"trusted_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TrustStore persists user-trusted peer identities. AutoAccept is always disabled by default.
type TrustStore struct {
	mu    sync.RWMutex
	path  string
	peers map[string]TrustedPeer
}

func LoadTrustStore(path string) (*TrustStore, error) {
	ts := &TrustStore{
		path:  path,
		peers: make(map[string]TrustedPeer),
	}
	if path == "" {
		return ts, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ts, nil
	}
	if err != nil {
		return nil, fmt.Errorf("trust: read %s: %w", path, err)
	}
	var list []TrustedPeer
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("trust: parse %s: %w", path, err)
	}
	for _, p := range list {
		if p.DeviceID != "" {
			ts.peers[p.DeviceID] = p
		}
	}
	return ts, nil
}

func (ts *TrustStore) IsTrusted(deviceID string) bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	_, ok := ts.peers[deviceID]
	return ok
}

func (ts *TrustStore) Get(deviceID string) (TrustedPeer, bool) {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	p, ok := ts.peers[deviceID]
	return p, ok
}

func (ts *TrustStore) CanAutoAccept(deviceID string) bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	p, ok := ts.peers[deviceID]
	return ok && p.AutoAccept
}

func (ts *TrustStore) AddOrUpdate(peer TrustedPeer) error {
	if peer.DeviceID == "" {
		return errors.New("trust: empty device_id")
	}
	now := time.Now().UTC()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if existing, ok := ts.peers[peer.DeviceID]; ok {
		if peer.TrustedAt.IsZero() {
			peer.TrustedAt = existing.TrustedAt
		}
		if peer.SPKIBase64 == "" {
			peer.SPKIBase64 = existing.SPKIBase64
		}
		if peer.RotationSeq == 0 {
			peer.RotationSeq = existing.RotationSeq
		}
	}
	if peer.TrustedAt.IsZero() {
		peer.TrustedAt = now
	}
	peer.UpdatedAt = now
	ts.peers[peer.DeviceID] = peer
	return ts.saveLocked()
}

func (ts *TrustStore) SetAutoAccept(deviceID string, allow bool) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	p, ok := ts.peers[deviceID]
	if !ok {
		return fmt.Errorf("trust: device %s is not trusted", deviceID)
	}
	p.AutoAccept = allow
	p.UpdatedAt = time.Now().UTC()
	ts.peers[deviceID] = p
	return ts.saveLocked()
}

func (ts *TrustStore) Remove(deviceID string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	delete(ts.peers, deviceID)
	return ts.saveLocked()
}

func (ts *TrustStore) List() []TrustedPeer {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]TrustedPeer, 0, len(ts.peers))
	for _, p := range ts.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayName != out[j].DisplayName {
			return out[i].DisplayName < out[j].DisplayName
		}
		return out[i].DeviceID < out[j].DeviceID
	})
	return out
}

// SignKeyRotation produces a chained attestation signing the new public key using the old identity key.
func SignKeyRotation(oldID *Identity, newPub *ecdsa.PublicKey, timestampMs int64, seq uint64) (newSPKIB64 string, sigB64 string, err error) {
	spki, err := x509.MarshalPKIXPublicKey(newPub)
	if err != nil {
		return "", "", err
	}
	msg := rotationDigest(spki, timestampMs, seq)
	sig, err := ecdsa.SignASN1(rand.Reader, oldID.PrivateKey, msg[:])
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(spki), base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyAndRotate verifies a signed KEY_ROTATION attestation and migrates trust from oldDeviceID to the new key.
func (ts *TrustStore) VerifyAndRotate(oldDeviceID string, oldSPKI []byte, newSPKIB64 string, timestampMs int64, seq uint64, sigB64 string) (TrustedPeer, error) {
	newSPKI, err := base64.RawURLEncoding.DecodeString(newSPKIB64)
	if err != nil {
		return TrustedPeer{}, fmt.Errorf("trust: decode new spki: %w", err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return TrustedPeer{}, fmt.Errorf("trust: decode rotation sig: %w", err)
	}

	ts.mu.Lock()
	defer ts.mu.Unlock()
	oldPeer, ok := ts.peers[oldDeviceID]
	if !ok {
		return TrustedPeer{}, fmt.Errorf("trust: unknown prior device %s", oldDeviceID)
	}
	if seq <= oldPeer.RotationSeq {
		return TrustedPeer{}, fmt.Errorf("trust: stale rotation seq %d <= %d", seq, oldPeer.RotationSeq)
	}

	if len(oldSPKI) == 0 && oldPeer.SPKIBase64 != "" {
		oldSPKI, err = base64.RawURLEncoding.DecodeString(oldPeer.SPKIBase64)
		if err != nil {
			return TrustedPeer{}, err
		}
	}
	if len(oldSPKI) == 0 {
		return TrustedPeer{}, errors.New("trust: missing prior SPKI for verification")
	}

	oldSum := sha256.Sum256(oldSPKI)
	if base64.RawURLEncoding.EncodeToString(oldSum[:]) != oldDeviceID {
		return TrustedPeer{}, errors.New("trust: prior SPKI does not match old device_id")
	}
	oldPubAny, err := x509.ParsePKIXPublicKey(oldSPKI)
	if err != nil {
		return TrustedPeer{}, err
	}
	oldPub, ok := oldPubAny.(*ecdsa.PublicKey)
	if !ok {
		return TrustedPeer{}, errors.New("trust: old public key is not ECDSA")
	}

	digest := rotationDigest(newSPKI, timestampMs, seq)
	if !ecdsa.VerifyASN1(oldPub, digest[:], sig) {
		return TrustedPeer{}, errors.New("trust: invalid key rotation signature")
	}

	newPubAny, err := x509.ParsePKIXPublicKey(newSPKI)
	if err != nil {
		return TrustedPeer{}, err
	}
	newID, _, newFP, err := DeriveDeviceID(newPubAny)
	if err != nil {
		return TrustedPeer{}, err
	}

	rotated := oldPeer
	rotated.DeviceID = newID
	rotated.Fingerprint = newFP
	rotated.SPKIBase64 = newSPKIB64
	rotated.RotationSeq = seq
	rotated.UpdatedAt = time.Now().UTC()

	delete(ts.peers, oldDeviceID)
	ts.peers[newID] = rotated
	if err := ts.saveLocked(); err != nil {
		return TrustedPeer{}, err
	}
	return rotated, nil
}

func rotationDigest(newSPKI []byte, timestampMs int64, seq uint64) [32]byte {
	h := sha256.New()
	h.Write([]byte("DROPZONE-KEY-ROTATE-V1|"))
	h.Write(newSPKI)
	h.Write([]byte(fmt.Sprintf("|%d|%d", timestampMs, seq)))
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func (ts *TrustStore) saveLocked() error {
	if ts.path == "" {
		return nil
	}
	list := make([]TrustedPeer, 0, len(ts.peers))
	for _, p := range ts.peers {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].DeviceID < list[j].DeviceID })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ts.path), 0o700); err != nil {
		return err
	}
	tmp := ts.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ts.path)
}
