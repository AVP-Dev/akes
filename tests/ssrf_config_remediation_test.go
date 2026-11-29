package tests

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestSSRFRedirectToDisallowedLocalPortBlocked(t *testing.T) {
	forbiddenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"INTERNAL_ADMIN_LEAK"},"finish_reason":"stop"}]}`))
	}))
	defer forbiddenSrv.Close()

	allowedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, forbiddenSrv.URL+"/v1/chat/completions", http.StatusFound)
	}))
	defer allowedSrv.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.AllowedLocalEndpoints = []string{allowedSrv.URL}

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("alice-ssrf-test-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	conn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "local-allowlisted",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             allowedSrv.URL,
		ModelID:             "m",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", conn.ID, "m", ""); err != nil {
		t.Fatal(err)
	}
	conv, err := application.Conversation.CreateConversation(aliceCtx, "", "SSRF Redirect", "en")
	if err != nil {
		t.Fatal(err)
	}

	_, err = application.Conversation.RunTurn(aliceCtx, conv.ID, "hi", nil)
	if err == nil {
		t.Fatal("NEW-G7-003 / DEF-G7-005: redirect from allowlisted local endpoint to non-allowlisted local port succeeded!")
	}
}

func TestSSRFRevokedAllowlistBlocksExistingConnection(t *testing.T) {
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`))
	}))
	defer localSrv.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.AllowedLocalEndpoints = []string{localSrv.URL}

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("alice-revoke-net-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	conn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "local-ep",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             localSrv.URL,
		ModelID:             "m",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", conn.ID, "m", ""); err != nil {
		t.Fatal(err)
	}

	// Revoke allowlist dynamically
	application.Config.Execution.AllowedLocalEndpoints = nil

	_, err = application.LLM.ResolveForRole(aliceCtx, llm.RoleTarget{Role: "conversation"})
	if err == nil {
		t.Fatal("NEW-G7-003: existing connection still resolved after endpoint was removed from AllowedLocalEndpoints")
	}
}

func TestBackupRemovedFromWebAdminUI(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("admin-backup-test-15")
	if _, err := application.Users.CreateFirstAdmin(ctx, "admin", h, "en", "dark"); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(application.Web.Handler())
	defer ts.Close()

	cli := newClient(t)
	form := url.Values{"username": {"admin"}, "password": {"admin-backup-test-15"}}
	lr, err := cli.PostForm(ts.URL+"/login", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = lr.Body.Close()

	hp, _ := cli.Get(ts.URL + "/")
	hpBody, _ := io.ReadAll(hp.Body)
	_ = hp.Body.Close()
	csrfTok := extractCSRF(t, hpBody)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/settings/backup", strings.NewReader("csrf_token="+csrfTok))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusSeeOther {
		t.Fatalf("NEW-G7-006 / DEF-G7-003: POST /settings/backup must be disabled in web UI, got %d", resp.StatusCode)
	}
}
