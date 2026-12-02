//go:build darwin

package security

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinNativeKeychainLiveRoundTripAndMigration(t *testing.T) {
	t.Setenv("AKES_MASTER_KEY", "")
	t.Setenv("AKES_DISABLE_KEYRING", "")

	kr := NewOSKeyring("")
	if !kr.Available() {
		t.Skip("macOS security CLI unavailable")
	}

	dir := t.TempDir()
	keyPath := filepath.Join(dir, ".akes.master.key")
	svc := "AKES-Live-Test"
	acct := DefaultKeyringAccount(keyPath)
	t.Cleanup(func() {
		_ = kr.Delete(svc, acct)
	})

	// 1. Direct Keychain Set via `security -i` (stdin, not argv) + Get readback.
	if err := kr.Set(svc, acct, "dGVzdC1zZWNyZXQtdmFsdWUtMTIzNDU2Nzg5MDEyMzQ1Njc4OTA="); err != nil {
		if errors.Is(err, ErrKeyringUnavailable) {
			t.Skipf("macOS login keychain locked/unavailable in this session: %v", err)
		}
		t.Fatalf("native macOS Keychain Set failed: %v", err)
	}
	got, err := kr.Get(svc, acct)
	if err != nil {
		t.Fatalf("native macOS Keychain Get failed: %v", err)
	}
	if got != "dGVzdC1zZWNyZXQtdmFsdWUtMTIzNDU2Nzg5MDEyMzQ1Njc4OTA=" {
		t.Fatalf("Keychain value mismatch: %q", got)
	}
	if err := kr.Delete(svc, acct); err != nil {
		t.Fatalf("native macOS Keychain Delete failed: %v", err)
	}

	// 2. Full Vault migration from .akes.master.key -> native macOS Keychain.
	legacy, err := OpenOrCreateVault(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	nonce, ct, err := legacy.Seal("native-darwin-secret", "usr:1")
	if err != nil {
		t.Fatal(err)
	}

	migrated, st, err := OpenOrCreateVaultWithOptions(VaultOptions{
		KeyPath:        keyPath,
		UseOSKeyring:   true,
		KeyringService: svc,
		KeyringAccount: acct,
		Keyring:        kr,
	})
	if err != nil {
		t.Fatalf("OpenOrCreateVaultWithOptions migrate failed: %v", err)
	}
	if !st.Migrated || st.Source != "keyring:macos-keychain" {
		t.Fatalf("unexpected migration status on native Keychain: %+v", st)
	}
	if _, err := os.Stat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected legacy file removed after verified macOS Keychain migration, err=%v", err)
	}

	// Re-open strictly from macOS Keychain.
	reopened, st2, err := OpenOrCreateVaultWithOptions(VaultOptions{
		KeyPath:        keyPath,
		UseOSKeyring:   true,
		KeyringService: svc,
		KeyringAccount: acct,
		Keyring:        kr,
	})
	if err != nil {
		t.Fatalf("reopen from macOS Keychain failed: %v", err)
	}
	if st2.Source != "keyring:macos-keychain" || reopened.Fingerprint() != migrated.Fingerprint() {
		t.Fatalf("fingerprint/source mismatch after Keychain reopen: %+v", st2)
	}
	plain, err := reopened.Open(nonce, ct, "usr:1")
	if err != nil || plain != "native-darwin-secret" {
		t.Fatalf("decrypt from native Keychain failed: plain=%q err=%v", plain, err)
	}

	// Delete entry and confirm fail-closed ErrVaultRecoveryRequired (no silent re-keying).
	if err := kr.Delete(svc, acct); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenOrCreateVaultWithOptions(VaultOptions{
		KeyPath:        keyPath,
		UseOSKeyring:   true,
		KeyringService: svc,
		KeyringAccount: acct,
		Keyring:        kr,
	}); !errors.Is(err, ErrVaultRecoveryRequired) {
		t.Fatalf("expected ErrVaultRecoveryRequired after Keychain deletion, got %v", err)
	}
}
