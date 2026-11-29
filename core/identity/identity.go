package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identity holds the persistent ECDSA P-256 cryptographic identity of this device.
type Identity struct {
	PrivateKey  *ecdsa.PrivateKey
	Certificate *x509.Certificate
	CertDER     []byte
	DeviceID    string // 43-char base64url(SHA-256(DER_SPKI))
	DeviceIDRaw [32]byte
	Fingerprint string // Human-verifiable 4-char uppercase hex groups (first 8 bytes)
}

// DeviceIDTag returns the first 4 bytes of DeviceIDRaw for the 31-byte BLE advertisement hint.
func (id *Identity) DeviceIDTag() [4]byte {
	var tag [4]byte
	copy(tag[:], id.DeviceIDRaw[:4])
	return tag
}

// ShortID returns the first 8 hex characters of DeviceIDRaw for DNS-SD instance disambiguation.
func (id *Identity) ShortID() string {
	return hex.EncodeToString(id.DeviceIDRaw[:4])
}

// LoadOrCreate loads an existing ECDSA P-256 identity key from keyPath or generates and persists a new one.
// Platform-specific DPAPI / Keyring wrappers can wrap the persisted bytes; baseline uses owner-only 0600 files.
func LoadOrCreate(keyPath string, commonName string) (*Identity, error) {
	if keyPath != "" {
		if data, err := os.ReadFile(keyPath); err == nil {
			priv, parseErr := parsePrivateKeyPEM(data)
			if parseErr == nil {
				return fromPrivateKey(priv, commonName)
			}
			return nil, fmt.Errorf("identity: corrupt key at %s: %w", keyPath, parseErr)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("identity: read key %s: %w", keyPath, err)
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: generate P-256 key: %w", err)
	}

	if keyPath != "" {
		if err := savePrivateKeyPEM(keyPath, priv); err != nil {
			return nil, err
		}
	}
	return fromPrivateKey(priv, commonName)
}

// DeriveDeviceID computes the canonical 43-char base64url(SHA-256(DER_SPKI)) and raw digest from a public key.
func DeriveDeviceID(pub any) (string, [32]byte, string, error) {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", [32]byte{}, "", fmt.Errorf("identity: marshal SPKI: %w", err)
	}
	sum := sha256.Sum256(spki)
	encoded := base64.RawURLEncoding.EncodeToString(sum[:])
	fp := FormatFingerprint(sum[:])
	return encoded, sum, fp, nil
}

// FormatFingerprint formats the first 8 bytes of a SHA-256 digest as uppercase 4-char hex groups.
func FormatFingerprint(digest []byte) string {
	if len(digest) < 8 {
		return strings.ToUpper(hex.EncodeToString(digest))
	}
	h := strings.ToUpper(hex.EncodeToString(digest[:8]))
	return fmt.Sprintf("%s-%s-%s-%s", h[0:4], h[4:8], h[8:12], h[12:16])
}

func fromPrivateKey(priv *ecdsa.PrivateKey, commonName string) (*Identity, error) {
	deviceID, raw, fp, err := DeriveDeviceID(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	if commonName == "" {
		commonName = "DropZone-" + hex.EncodeToString(raw[:4])
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, fmt.Errorf("identity: serial: %w", err)
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"DropZone"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("identity: create X.509 certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("identity: parse self certificate: %w", err)
	}

	return &Identity{
		PrivateKey:  priv,
		Certificate: cert,
		CertDER:     certDER,
		DeviceID:    deviceID,
		DeviceIDRaw: raw,
		Fingerprint: fp,
	}, nil
}

func savePrivateKeyPEM(keyPath string, priv *ecdsa.PrivateKey) error {
	dir := filepath.Dir(keyPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("identity: mkdir %s: %w", dir, err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return fmt.Errorf("identity: marshal PKCS8: %w", err)
	}
	pemBytes := encodePrivateKeyPEM(der)

	tmp := keyPath + ".tmp"
	if err := os.WriteFile(tmp, pemBytes, 0o600); err != nil {
		return fmt.Errorf("identity: write temp key: %w", err)
	}
	if err := os.Rename(tmp, keyPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("identity: rename key: %w", err)
	}
	return nil
}

func encodePrivateKeyPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func parsePrivateKeyPEM(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("missing PEM block")
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	priv, ok := keyAny.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an ECDSA private key")
	}
	return priv, nil
}
