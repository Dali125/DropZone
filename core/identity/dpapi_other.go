//go:build !windows

package identity

// LoadOrCreatePlatform uses owner-only 0600 key storage on POSIX systems (Secret Service keyring wrapper added in daemon layer).
func LoadOrCreatePlatform(keyPath string, commonName string) (*Identity, error) {
	return LoadOrCreate(keyPath, commonName)
}
