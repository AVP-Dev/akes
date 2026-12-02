package security

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

var (
	// ErrKeyringUnavailable indicates no OS-native keyring/credential store is accessible in the current environment.
	ErrKeyringUnavailable = errors.New("os keyring unavailable")
	// ErrKeyringNotFound indicates the OS keyring is accessible, but the requested entry does not exist.
	ErrKeyringNotFound = errors.New("os keyring entry not found")
)

const DefaultKeyringService = "AKES"

// KeyringStore abstracts OS-native credential storage (macOS Keychain, Linux Secret Service, Windows DPAPI).
type KeyringStore interface {
	Name() string
	Available() bool
	Get(service, account string) (string, error)
	Set(service, account, secret string) error
	Delete(service, account string) error
}

// DefaultKeyringAccount derives a stable, deterministic account identifier scoped to keyPath
// so multiple data directories or test instances on the same host do not overwrite each other.
func DefaultKeyringAccount(keyPath string) string {
	clean := strings.TrimSpace(keyPath)
	if clean == "" {
		return "vault-master-key"
	}
	sum := sha256.Sum256([]byte(clean))
	return "vault-master-key-" + hex.EncodeToString(sum[:8])
}
