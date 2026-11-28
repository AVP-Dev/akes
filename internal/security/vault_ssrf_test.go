package security

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestVaultSealOpenAndFailClosed(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "akes.master.key")
	v, err := OpenOrCreateVault(keyPath)
	if err != nil {
		t.Fatalf("OpenOrCreateVault: %v", err)
	}
	nonce, ct, err := v.Seal("nvapi-secret-token-123", "usr_1:cred_1")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	pt, err := v.Open(nonce, ct, "usr_1:cred_1")
	if err != nil || pt != "nvapi-secret-token-123" {
		t.Fatalf("Open mismatch: pt=%q err=%v", pt, err)
	}
	// Wrong AAD (cross-user or cross-credential) must fail closed
	if _, err := v.Open(nonce, ct, "usr_2:cred_1"); !errors.Is(err, ErrVaultDecrypt) {
		t.Fatalf("expected ErrVaultDecrypt for wrong AAD, got %v", err)
	}
	// Nil vault must fail closed
	var nilVault *Vault
	if _, _, err := nilVault.Seal("x", "y"); !errors.Is(err, ErrVaultUnavailable) {
		t.Fatalf("expected ErrVaultUnavailable on nil vault, got %v", err)
	}
}

func TestSSRFPolicyAndCrossOriginRedirectStrip(t *testing.T) {
	// Metadata endpoint is always blocked, even when AllowPrivateNetwork=true
	for _, allowPriv := range []bool{false, true} {
		if _, err := ValidateOutboundURL("http://169.254.169.254/latest/meta-data/", OutboundPolicy{
			AllowPrivateNetwork: allowPriv,
			AllowPlainHTTP:      true,
		}); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("expected metadata blocked (allowPriv=%v), got %v", allowPriv, err)
		}
	}

	// Private IP blocked by default for cloud APIs
	if _, err := ValidateOutboundURL("https://192.168.1.10:11434/v1", OutboundPolicy{}); !errors.Is(err, ErrPrivateIPBlocked) {
		t.Fatalf("expected private IP blocked, got %v", err)
	}

	// Private IP + http allowed when explicitly configured for local model
	if _, err := ValidateOutboundURL("http://192.168.1.10:11434/v1", OutboundPolicy{
		AllowPrivateNetwork: true,
		AllowPlainHTTP:      true,
	}); err != nil {
		t.Fatalf("expected explicit local endpoint allowed, got %v", err)
	}

	// Cross-origin redirect must strip Authorization header
	var gotAuthOnTarget string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthOnTarget = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/v1/models", http.StatusFound)
	}))
	defer redirSrv.Close()

	cli := NewSafeHTTPClient(OutboundPolicy{AllowPrivateNetwork: true, AllowPlainHTTP: true})
	req, _ := http.NewRequest(http.MethodGet, redirSrv.URL, nil)
	req.Header.Set("Authorization", "Bearer super-secret-key")
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = resp.Body.Close()
	if gotAuthOnTarget != "" {
		t.Fatalf("expected Authorization stripped on cross-origin redirect, got %q", gotAuthOnTarget)
	}
}
