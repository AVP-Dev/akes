package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrVaultUnavailable      = errors.New("credential vault master key unavailable")
	ErrVaultDecrypt          = errors.New("credential vault decryption failed")
	ErrVaultRecoveryRequired = errors.New("credential vault master key missing from OS keyring; set AKES_MASTER_KEY to recover")
	ErrVaultRecoveryMismatch = errors.New("credential vault recovery key fingerprint mismatch")
)

// Vault provides AES-256-GCM encryption for user-supplied API keys stored in SQLite,
// using a 32-byte master key kept separate from the SQLite database and standard backups.
// Note: Host compromise or root/host-admin access to the master key compromises stored secrets.
type Vault struct {
	key    []byte // 32 bytes
	Status VaultStatus
}

// VaultOptions configures Vault initialization, OS keyring wrapping, migration, and recovery.
type VaultOptions struct {
	KeyPath        string
	UseOSKeyring   bool
	KeyringService string
	KeyringAccount string
	Keyring        KeyringStore
}

// VaultStatus describes how the Vault master key was loaded or migrated at startup.
type VaultStatus struct {
	Source    string `json:"source"`
	Backend   string `json:"backend,omitempty"`
	Migrated  bool   `json:"migrated,omitempty"`
	Recovered bool   `json:"recovered,omitempty"`
	Warning   string `json:"warning,omitempty"`
}

type vaultMetadata struct {
	Source    string `json:"source"`
	Backend   string `json:"backend,omitempty"`
	KeySHA256 string `json:"key_sha256"`
	UpdatedAt string `json:"updated_at"`
}

// Fingerprint returns the SHA-256 hex digest of the 32-byte Vault master key (never raw key material).
func (v *Vault) Fingerprint() string {
	if v == nil || len(v.key) != 32 {
		return ""
	}
	sum := sha256.Sum256(v.key)
	return hex.EncodeToString(sum[:])
}

// OpenOrCreateVault loads the master key from AKES_MASTER_KEY (base64/hex/passphrase) or keyPath.
// If keyPath does not exist and AKES_MASTER_KEY is unset, it generates a random 32-byte key with 0600 perms.
// Fails closed if the key file exists but is unreadable or corrupt; never falls back to plaintext.
func OpenOrCreateVault(keyPath string) (*Vault, error) {
	v, _, err := OpenOrCreateVaultWithOptions(VaultOptions{
		KeyPath:      keyPath,
		UseOSKeyring: strings.TrimSpace(os.Getenv("AKES_VAULT_KEYRING")) == "1",
	})
	return v, err
}

// OpenOrCreateVaultWithOptions loads or initializes the Vault master key with optional OS Keychain / DPAPI storage,
// safe legacy file migration, anti-corruption recovery detection, and deterministic file fallback.
func OpenOrCreateVaultWithOptions(opts VaultOptions) (*Vault, VaultStatus, error) {
	metaPath := ""
	if strings.TrimSpace(opts.KeyPath) != "" {
		metaPath = opts.KeyPath + ".meta.json"
	}
	meta, metaErr := readVaultMetadata(metaPath)

	if envKey := strings.TrimSpace(os.Getenv("AKES_MASTER_KEY")); envKey != "" {
		key := decodeEnvMasterKey(envKey)
		if metaErr == nil && meta.KeySHA256 != "" {
			actualFP := keyFingerprint(key)
			if subtle.ConstantTimeCompare([]byte(actualFP), []byte(meta.KeySHA256)) != 1 {
				return nil, VaultStatus{}, fmt.Errorf("%w: AKES_MASTER_KEY does not match recorded vault fingerprint", ErrVaultRecoveryMismatch)
			}
		}
		st := VaultStatus{Source: "env"}
		if opts.UseOSKeyring && metaErr == nil && meta.Source == "keyring" {
			kr := resolveKeyring(opts)
			svc, acct := resolveKeyringIdentity(opts)
			if kr != nil && kr.Available() {
				if _, gErr := kr.Get(svc, acct); errors.Is(gErr, ErrKeyringNotFound) {
					if sErr := writeAndVerifyKeyring(kr, svc, acct, key); sErr == nil {
						st.Recovered = true
						st.Backend = kr.Name()
					}
				}
			}
		}
		return &Vault{key: key, Status: st}, st, nil
	}

	if strings.TrimSpace(opts.KeyPath) == "" {
		return nil, VaultStatus{}, ErrVaultUnavailable
	}

	if opts.UseOSKeyring {
		kr := resolveKeyring(opts)
		svc, acct := resolveKeyringIdentity(opts)
		if kr != nil && kr.Available() {
			secretStr, gErr := kr.Get(svc, acct)
			if gErr == nil {
				decoded, decErr := decodeKeyB64(secretStr)
				if decErr != nil {
					return nil, VaultStatus{}, fmt.Errorf("%w: invalid keyring master key format (%v)", ErrVaultUnavailable, decErr)
				}
				if metaErr == nil && meta.KeySHA256 != "" && subtle.ConstantTimeCompare([]byte(keyFingerprint(decoded)), []byte(meta.KeySHA256)) != 1 {
					return nil, VaultStatus{}, fmt.Errorf("%w: OS keyring entry fingerprint differs from vault metadata", ErrVaultRecoveryMismatch)
				}
				st := VaultStatus{Source: "keyring:" + kr.Name(), Backend: kr.Name()}
				// Scrub redundant legacy key file once verified keyring match exists.
				if legacyKey, lErr := readKeyFile(opts.KeyPath); lErr == nil {
					if subtle.ConstantTimeCompare(legacyKey, decoded) == 1 {
						_ = writeVaultMetadata(metaPath, "keyring", kr.Name(), decoded)
						_ = os.Remove(opts.KeyPath)
					}
				} else if metaErr != nil {
					_ = writeVaultMetadata(metaPath, "keyring", kr.Name(), decoded)
				}
				return &Vault{key: decoded, Status: st}, st, nil
			}

			if errors.Is(gErr, ErrKeyringNotFound) {
				// Case 1: Legacy plaintext key file exists -> atomic migrate & verify into OS keyring.
				legacyKey, lErr := readKeyFile(opts.KeyPath)
				if lErr == nil {
					if mErr := migrateLegacyFileToKeyring(kr, svc, acct, opts.KeyPath, metaPath, legacyKey); mErr == nil {
						st := VaultStatus{
							Source:   "keyring:" + kr.Name(),
							Backend:  kr.Name(),
							Migrated: true,
						}
						return &Vault{key: legacyKey, Status: st}, st, nil
					} else {
						// Safe fallback: preserve legacy key file untouched.
						st := VaultStatus{
							Source:  "file_fallback",
							Warning: fmt.Sprintf("OS keyring migration failed (%v); using key file", mErr),
						}
						return &Vault{key: legacyKey, Status: st}, st, nil
					}
				}
				if !errors.Is(lErr, os.ErrNotExist) {
					return nil, VaultStatus{}, fmt.Errorf("%w: %v", ErrVaultUnavailable, lErr)
				}

				// Case 2: No file, yet .meta.json previously bound vault to keyring -> fail closed for recovery!
				if metaErr == nil && meta.Source == "keyring" {
					return nil, VaultStatus{}, fmt.Errorf("%w (fingerprint=%s)", ErrVaultRecoveryRequired, meta.KeySHA256)
				}

				// Case 3: Fresh vault creation directly in OS keyring.
				newKey, gErr2 := generateRandomKey()
				if gErr2 != nil {
					return nil, VaultStatus{}, gErr2
				}
				if wErr := writeAndVerifyKeyring(kr, svc, acct, newKey); wErr == nil {
					_ = writeVaultMetadata(metaPath, "keyring", kr.Name(), newKey)
					st := VaultStatus{Source: "keyring:" + kr.Name(), Backend: kr.Name()}
					return &Vault{key: newKey, Status: st}, st, nil
				}
				// Keyring write failed: fall back cleanly to 0600 file.
				if fErr := writeKeyFile(opts.KeyPath, newKey); fErr != nil {
					return nil, VaultStatus{}, fErr
				}
				_ = writeVaultMetadata(metaPath, "file", "", newKey)
				st := VaultStatus{
					Source:  "file_fallback",
					Warning: "OS keyring write failed; stored master key in 0600 file",
				}
				return &Vault{key: newKey, Status: st}, st, nil
			}

			// Keyring temporarily unavailable / locked.
			if legacyKey, lErr := readKeyFile(opts.KeyPath); lErr == nil {
				st := VaultStatus{
					Source:  "file_fallback",
					Warning: fmt.Sprintf("OS keyring unavailable (%v); using existing key file", gErr),
				}
				return &Vault{key: legacyKey, Status: st}, st, nil
			}
			if metaErr == nil && meta.Source == "keyring" {
				return nil, VaultStatus{}, fmt.Errorf("%w: %v", ErrVaultUnavailable, gErr)
			}
			newKey, genErr := generateRandomKey()
			if genErr != nil {
				return nil, VaultStatus{}, genErr
			}
			if fErr := writeKeyFile(opts.KeyPath, newKey); fErr != nil {
				return nil, VaultStatus{}, fErr
			}
			_ = writeVaultMetadata(metaPath, "file", "", newKey)
			st := VaultStatus{
				Source:  "file_fallback",
				Warning: fmt.Sprintf("OS keyring unavailable (%v); initialized 0600 key file", gErr),
			}
			return &Vault{key: newKey, Status: st}, st, nil
		}

		// Keyring not available at all (e.g., headless Linux without DBus).
		if metaErr == nil && meta.Source == "keyring" {
			if legacyKey, lErr := readKeyFile(opts.KeyPath); lErr == nil {
				st := VaultStatus{Source: "file_fallback", Warning: "OS keyring unavailable; using fallback key file"}
				return &Vault{key: legacyKey, Status: st}, st, nil
			}
			return nil, VaultStatus{}, fmt.Errorf("%w: vault previously stored in OS keyring (%s) which is unavailable", ErrVaultRecoveryRequired, meta.Backend)
		}
	}

	// Standard file-backed vault path (Server mode or keyring disabled/unavailable fallback).
	if key, err := readKeyFile(opts.KeyPath); err == nil {
		source := "file"
		warn := ""
		if opts.UseOSKeyring {
			source = "file_fallback"
			warn = "OS keyring unavailable; using existing key file"
		}
		st := VaultStatus{Source: source, Warning: warn}
		return &Vault{key: key, Status: st}, st, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, VaultStatus{}, fmt.Errorf("%w: %v", ErrVaultUnavailable, err)
	}

	key, err := generateRandomKey()
	if err != nil {
		return nil, VaultStatus{}, err
	}
	if err := writeKeyFile(opts.KeyPath, key); err != nil {
		return nil, VaultStatus{}, err
	}
	_ = writeVaultMetadata(metaPath, "file", "", key)
	source := "file"
	warn := ""
	if opts.UseOSKeyring {
		source = "file_fallback"
		warn = "OS keyring unavailable; initialized 0600 key file"
	}
	st := VaultStatus{Source: source, Warning: warn}
	return &Vault{key: key, Status: st}, st, nil
}

func decodeEnvMasterKey(envKey string) []byte {
	if raw, err := base64.StdEncoding.DecodeString(envKey); err == nil && len(raw) == 32 {
		return raw
	}
	sum := sha256.Sum256([]byte(envKey))
	return sum[:]
}

func decodeKeyB64(raw string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("expected 32-byte base64 key")
	}
	return decoded, nil
}

func keyFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

func resolveKeyring(opts VaultOptions) KeyringStore {
	if opts.Keyring != nil {
		return opts.Keyring
	}
	return NewOSKeyring(filepath.Dir(opts.KeyPath))
}

func resolveKeyringIdentity(opts VaultOptions) (string, string) {
	svc := strings.TrimSpace(opts.KeyringService)
	if svc == "" {
		svc = DefaultKeyringService
	}
	acct := strings.TrimSpace(opts.KeyringAccount)
	if acct == "" {
		acct = DefaultKeyringAccount(opts.KeyPath)
	}
	return svc, acct
}

func generateRandomKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVaultUnavailable, err)
	}
	return key, nil
}

func readKeyFile(keyPath string) ([]byte, error) {
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	decoded, decErr := decodeKeyB64(string(raw))
	if decErr != nil {
		return nil, fmt.Errorf("invalid master key format at %s", keyPath)
	}
	return decoded, nil
}

func writeKeyFile(keyPath string, key []byte) error {
	if mkErr := os.MkdirAll(filepath.Dir(keyPath), 0o700); mkErr != nil {
		return fmt.Errorf("%w: %v", ErrVaultUnavailable, mkErr)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	tmp := keyPath + ".tmp"
	if wErr := os.WriteFile(tmp, []byte(encoded), 0o600); wErr != nil {
		return fmt.Errorf("%w: %v", ErrVaultUnavailable, wErr)
	}
	if rErr := os.Rename(tmp, keyPath); rErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%w: %v", ErrVaultUnavailable, rErr)
	}
	return nil
}

func writeAndVerifyKeyring(kr KeyringStore, service, account string, key []byte) error {
	encoded := base64.StdEncoding.EncodeToString(key)
	if err := kr.Set(service, account, encoded); err != nil {
		return err
	}
	readBack, err := kr.Get(service, account)
	if err != nil {
		return err
	}
	decoded, err := decodeKeyB64(readBack)
	if err != nil || subtle.ConstantTimeCompare(decoded, key) != 1 {
		return errors.New("keyring verification readback mismatch")
	}
	return nil
}

func migrateLegacyFileToKeyring(kr KeyringStore, service, account, keyPath, metaPath string, key []byte) error {
	if err := writeAndVerifyKeyring(kr, service, account, key); err != nil {
		return err
	}
	if err := writeVaultMetadata(metaPath, "keyring", kr.Name(), key); err != nil {
		return err
	}
	_ = os.Remove(keyPath)
	return nil
}

func readVaultMetadata(metaPath string) (vaultMetadata, error) {
	if metaPath == "" {
		return vaultMetadata{}, os.ErrNotExist
	}
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return vaultMetadata{}, err
	}
	var m vaultMetadata
	if err := json.Unmarshal(data, &m); err != nil {
		return vaultMetadata{}, err
	}
	return m, nil
}

func writeVaultMetadata(metaPath, source, backend string, key []byte) error {
	if metaPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		return err
	}
	m := vaultMetadata{
		Source:    source,
		Backend:   backend,
		KeySHA256: keyFingerprint(key),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := metaPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, metaPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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
