package security

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type mockKeyring struct {
	name      string
	available bool
	getErr    error
	setErr    error
	items     map[string]string
}

func newMockKeyring(available bool) *mockKeyring {
	return &mockKeyring{
		name:      "mock-keyring",
		available: available,
		items:     make(map[string]string),
	}
}

func (m *mockKeyring) Name() string    { return m.name }
func (m *mockKeyring) Available() bool { return m.available }
func (m *mockKeyring) Get(service, account string) (string, error) {
	if !m.available {
		return "", ErrKeyringUnavailable
	}
	if m.getErr != nil {
		return "", m.getErr
	}
	v, ok := m.items[service+":"+account]
	if !ok {
		return "", ErrKeyringNotFound
	}
	return v, nil
}
func (m *mockKeyring) Set(service, account, secret string) error {
	if !m.available {
		return ErrKeyringUnavailable
	}
	if m.setErr != nil {
		return m.setErr
	}
	m.items[service+":"+account] = secret
	return nil
}
func (m *mockKeyring) Delete(service, account string) error {
	delete(m.items, service+":"+account)
	return nil
}

func TestVaultOSKeyringMigrationRecoveryAndFallback(t *testing.T) {
	t.Setenv("AKES_MASTER_KEY", "")

	t.Run("migrates legacy key file to keyring cleanly and preserves decryption", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, ".akes.master.key")
		legacyVault, err := OpenOrCreateVault(keyPath)
		if err != nil {
			t.Fatalf("create legacy vault: %v", err)
		}
		nonce, ct, err := legacyVault.Seal("top-secret-api-key", "usr1:cred1")
		if err != nil {
			t.Fatalf("seal legacy: %v", err)
		}

		kr := newMockKeyring(true)
		migratedVault, st, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		})
		if err != nil {
			t.Fatalf("migrate vault: %v", err)
		}
		if !st.Migrated || st.Source != "keyring:mock-keyring" {
			t.Fatalf("unexpected migration status: %+v", st)
		}
		if _, err := os.Stat(keyPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected legacy plaintext file removed after verified migration, got err=%v", err)
		}
		if _, err := os.Stat(keyPath + ".meta.json"); err != nil {
			t.Fatalf("expected metadata file after migration: %v", err)
		}
		plain, err := migratedVault.Open(nonce, ct, "usr1:cred1")
		if err != nil || plain != "top-secret-api-key" {
			t.Fatalf("decrypt with migrated vault failed: plain=%q err=%v", plain, err)
		}

		// Subsequent restart reads directly from keyring.
		reopened, st2, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		})
		if err != nil {
			t.Fatalf("reopen keyring vault: %v", err)
		}
		if st2.Migrated || st2.Source != "keyring:mock-keyring" {
			t.Fatalf("unexpected reopen status: %+v", st2)
		}
		if plain2, err := reopened.Open(nonce, ct, "usr1:cred1"); err != nil || plain2 != "top-secret-api-key" {
			t.Fatalf("decrypt after reopen failed: plain=%q err=%v", plain2, err)
		}

		// Recovery protection: wiping keyring while metadata exists fails closed instead of silent re-keying.
		kr.items = make(map[string]string)
		if _, _, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		}); !errors.Is(err, ErrVaultRecoveryRequired) {
			t.Fatalf("expected ErrVaultRecoveryRequired when keyring wiped, got %v", err)
		}

		// Wrong recovery key fails closed with ErrVaultRecoveryMismatch.
		wrongKey := make([]byte, 32)
		t.Setenv("AKES_MASTER_KEY", base64.StdEncoding.EncodeToString(wrongKey))
		if _, _, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		}); !errors.Is(err, ErrVaultRecoveryMismatch) {
			t.Fatalf("expected ErrVaultRecoveryMismatch for wrong AKES_MASTER_KEY, got %v", err)
		}

		// Matching recovery key restores Vault and re-heals OS keyring.
		t.Setenv("AKES_MASTER_KEY", base64.StdEncoding.EncodeToString(migratedVault.key))
		recovered, stRec, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		})
		if err != nil {
			t.Fatalf("recovery failed: %v", err)
		}
		if !stRec.Recovered || stRec.Source != "env" {
			t.Fatalf("expected Recovered=true, got %+v", stRec)
		}
		if plain3, err := recovered.Open(nonce, ct, "usr1:cred1"); err != nil || plain3 != "top-secret-api-key" {
			t.Fatalf("decrypt after recovery failed: plain=%q err=%v", plain3, err)
		}
		// Now keyring should be re-seeded cleanly without needing env var.
		t.Setenv("AKES_MASTER_KEY", "")
		if _, stAfter, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      kr,
		}); err != nil || stAfter.Source != "keyring:mock-keyring" {
			t.Fatalf("expected auto-healed keyring after recovery, got status=%+v err=%v", stAfter, err)
		}
	})

	t.Run("safe non-destructive fallback when keyring fails or is unavailable", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, ".akes.master.key")
		v0, err := OpenOrCreateVault(keyPath)
		if err != nil {
			t.Fatalf("create legacy key: %v", err)
		}
		krFail := newMockKeyring(true)
		krFail.setErr = errors.New("keychain locked")

		v1, st, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath,
			UseOSKeyring: true,
			Keyring:      krFail,
		})
		if err != nil {
			t.Fatalf("fallback on migration error failed: %v", err)
		}
		if st.Source != "file_fallback" || st.Migrated {
			t.Fatalf("expected file_fallback without Migrated=true, got %+v", st)
		}
		if v1.Fingerprint() != v0.Fingerprint() {
			t.Fatal("fallback changed vault key unexpectedly")
		}
		if _, err := os.Stat(keyPath); err != nil {
			t.Fatalf("expected legacy key file preserved on fallback: %v", err)
		}

		// Headless environment with unavailable keyring initializes 0600 file cleanly.
		dir2 := t.TempDir()
		keyPath2 := filepath.Join(dir2, ".akes.master.key")
		krOff := newMockKeyring(false)
		v2, st2, err := OpenOrCreateVaultWithOptions(VaultOptions{
			KeyPath:      keyPath2,
			UseOSKeyring: true,
			Keyring:      krOff,
		})
		if err != nil {
			t.Fatalf("headless fallback init failed: %v", err)
		}
		if st2.Source != "file_fallback" || v2.Fingerprint() == "" {
			t.Fatalf("unexpected headless init result: %+v", st2)
		}
	})
}
