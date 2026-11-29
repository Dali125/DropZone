//go:build windows

package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	crypt32              = syscall.NewLazyDLL("crypt32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procCryptProtectData = crypt32.NewProc("CryptProtectData")
	procCryptUnprotect   = crypt32.NewProc("CryptUnprotectData")
	procLocalFree        = kernel32.NewProc("LocalFree")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

// LoadOrCreatePlatform loads or generates an ECDSA P-256 identity protected by Windows DPAPI.
func LoadOrCreatePlatform(keyPath string, commonName string) (*Identity, error) {
	if data, err := os.ReadFile(keyPath); err == nil {
		plain, decErr := dpapiUnprotect(data)
		if decErr != nil {
			return nil, fmt.Errorf("identity: DPAPI decrypt %s: %w", keyPath, decErr)
		}
		priv, parseErr := parsePrivateKeyPEM(plain)
		if parseErr != nil {
			return nil, fmt.Errorf("identity: parse DPAPI key: %w", parseErr)
		}
		return fromPrivateKey(priv, commonName)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("identity: read %s: %w", keyPath, err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("identity: generate P-256 key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	pemBytes := encodePrivateKeyPEM(der)
	protected, err := dpapiProtect(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("identity: DPAPI protect: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, err
	}
	tmp := keyPath + ".tmp"
	if err := os.WriteFile(tmp, protected, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, keyPath); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return fromPrivateKey(priv, commonName)
}

func dpapiProtect(plain []byte) ([]byte, error) {
	var inBlob, outBlob dataBlob
	if len(plain) > 0 {
		inBlob.cbData = uint32(len(plain))
		inBlob.pbData = &plain[0]
	}
	r1, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0, 0, 0, 0,
		0x01, // CRYPTPROTECT_UI_FORBIDDEN
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return nil, err
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	out := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	cp := make([]byte, len(out))
	copy(cp, out)
	return cp, nil
}

func dpapiUnprotect(cipher []byte) ([]byte, error) {
	var inBlob, outBlob dataBlob
	if len(cipher) > 0 {
		inBlob.cbData = uint32(len(cipher))
		inBlob.pbData = &cipher[0]
	}
	r1, _, err := procCryptUnprotect.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0, 0, 0, 0,
		0x01, // CRYPTPROTECT_UI_FORBIDDEN
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return nil, err
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	out := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	cp := make([]byte, len(out))
	copy(cp, out)
	return cp, nil
}
