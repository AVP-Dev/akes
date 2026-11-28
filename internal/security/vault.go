package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrVaultUnavailable = errors.New("credential vault master key unavailable")
	ErrVaultDecrypt     = errors.New("credential vault decryption failed")
)

// Vault provides AES-256-GCM encryption for user-supplied API keys stored in SQLite,
// using a 32-byte master key kept separate from the SQLite database and standard backups.
// Note: Host compromise or root/host-admin access to the master key compromises stored secrets.
type Vault struct {
	key []byte // 32 bytes
}

// OpenOrCreateVault loads the master key from AKES_MASTER_KEY (base64/hex/passphrase) or keyPath.
// If keyPath does not exist and AKES_MASTER_KEY is unset, it generates a random 32-byte key with 0600 perms.
// Fails closed if the key file exists but is unreadable or corrupt; never falls back to plaintext.
func OpenOrCreateVault(keyPath string) (*Vault, error) {
	if envKey := strings.TrimSpace(os.Getenv("AKES_MASTER_KEY")); envKey != "" {
		if raw, err := base64.StdEncoding.DecodeString(envKey); err == nil && len(raw) == 32 {
			return &Vault{key: raw}, nil
		}
		sum := sha256.Sum256([]byte(envKey))
		return &Vault{key: sum[:]}, nil
	}
	if strings.TrimSpace(keyPath) == "" {
		return nil, ErrVaultUnavailable
	}
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if decErr != nil || len(decoded) != 32 {
			return nil, fmt.Errorf("%w: invalid master key format at %s", ErrVaultUnavailable, keyPath)
		}
		return &Vault{key: decoded}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, err)
	}
	if mkErr := os.MkdirAll(filepath.Dir(keyPath), 0o700); mkErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, mkErr)
	}
	key := make([]byte, 32)
	if _, rErr := io.ReadFull(rand.Reader, key); rErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, rErr)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	tmp := keyPath + ".tmp"
	if wErr := os.WriteFile(tmp, []byte(encoded), 0o600); wErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, wErr)
	}
	if rErr := os.Rename(tmp, keyPath); rErr != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, rErr)
	}
	return &Vault{key: key}, nil
}

// Seal encrypts plaintext with AES-256-GCM bound to AAD (e.g. user_id + ":" + cred_id).
func (v *Vault) Seal(plaintext, aad string) (nonceB64, ciphertextB64 string, err error) {
	if v == nil || len(v.key) != 32 {
		return "", "", ErrVaultUnavailable
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", err
	}
	ct := gcm.Seal(nil, nonce, []byte(plaintext), []byte(aad))
	return base64.StdEncoding.EncodeToString(nonce), base64.StdEncoding.EncodeToString(ct), nil
}

// Open decrypts ciphertext with AES-256-GCM bound to AAD.
func (v *Vault) Open(nonceB64, ciphertextB64, aad string) (string, error) {
	if v == nil || len(v.key) != 32 {
		return "", ErrVaultUnavailable
	}
	nonce, err := base64.StdEncoding.DecodeString(nonceB64)
	if err != nil {
		return "", ErrVaultDecrypt
	}
	ct, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil {
		return "", ErrVaultDecrypt
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	pt, err := gcm.Open(nil, nonce, ct, []byte(aad))
	if err != nil {
		return "", ErrVaultDecrypt
	}
	return string(pt), nil
}
