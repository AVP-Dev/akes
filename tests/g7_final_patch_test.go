package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/usage"
)

func TestFinalPatchConcurrentMaxTokensViaMockLLM(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}

	var hits atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "m",
			"choices": []map[string]any{{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 50, "completion_tokens": 50, "total_tokens": 100},
		})
	}))
	defer srv.Close()

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("tok-budget-secret-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	conn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "local-tok",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             srv.URL,
		ModelID:             "m",
		MaxOutputTokens:     200,
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", conn.ID, "m", ""); err != nil {
		t.Fatal(err)
	}
	if err := application.Usage.SetBudget(aliceCtx, usage.Budget{MaxTokens: 800}); err != nil {
		t.Fatal(err)
	}

	c1, _ := application.Conversation.CreateConversation(aliceCtx, "", "C1", "en")
	c2, _ := application.Conversation.CreateConversation(aliceCtx, "", "C2", "en")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = application.Conversation.RunTurn(aliceCtx, c1.ID, "hello one", nil)
	}()
	go func() {
		defer wg.Done()
		_, _ = application.Conversation.RunTurn(aliceCtx, c2.ID, "hello two", nil)
	}()

	time.Sleep(150 * time.Millisecond)
	close(gate)
	wg.Wait()

	if hits.Load() != 1 {
		t.Fatalf("DEF-G7-007: expected at most 1 concurrent mock LLM call under MaxTokens=100, got %d", hits.Load())
	}
}

func TestFinalPatchCrossProcessPasswordResetCancelsWithoutSSE(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}

	started := make(chan struct{})
	canceled := make(chan struct{})
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-r.Context().Done():
			select {
			case <-canceled:
			default:
				close(canceled)
			}
		case <-done:
		}
	}))
	defer srv.Close()
	defer close(done)

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ctx := context.Background()
	h, _ := security.HashPassword("revoke-no-sse-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	conn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "slow-local",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             srv.URL,
		ModelID:             "m",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", conn.ID, "m", ""); err != nil {
		t.Fatal(err)
	}
	conv, _ := application.Conversation.CreateConversation(aliceCtx, "", "AsyncNoSSE", "en")

	// Start async turn WITHOUT opening any SSE stream.
	application.Conversation.StartTurnAsync(aliceCtx, conv.ID, "long query", nil)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for async LLM request to start")
	}

	// Simulate separate `akes set-password --user alice` process updating SQLite directly.
	newH, _ := security.HashPassword("alice-new-pass-15")
	if err := application.Users.UpdatePassword(context.Background(), alice.ID, newH, false); err != nil {
		t.Fatal(err)
	}

	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("DEF-G7-008/009: async LLM turn without open SSE was NOT canceled after auth_version change!")
	}
}

func TestFinalPatchUnifiedUserStorageQuotaAndAdminMBDisplay(t *testing.T) {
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
	h, _ := security.HashPassword("storage-quota-secret-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	// 1 MB limit for UI display check, then 100 bytes for repo+attachment check.
	if err := application.Users.SetLimits(ctx, alice.ID, 1, 1024*1024); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(application.Web.Handler())
	defer ts.Close()
	cli := newClient(t)
	_, _ = cli.PostForm(ts.URL+"/login", url.Values{"username": {"alice"}, "password": {"storage-quota-secret-15"}})
	admResp, err := cli.Get(ts.URL + "/admin")
	if err != nil {
		t.Fatal(err)
	}
	admBody, _ := io.ReadAll(admResp.Body)
	_ = admResp.Body.Close()
	if strings.Contains(string(admBody), `name="max_storage_mb" min="0" value="1048576"`) {
		t.Fatal("DEF-G7-012: /admin max_storage_mb input displays raw bytes (1048576) instead of MB (1)!")
	}

	// Now set 100-byte limit and put 80 bytes in repositories/<user_id>.
	if err := application.Users.SetLimits(ctx, alice.ID, 1, 100); err != nil {
		t.Fatal(err)
	}
	alice, _ = application.Users.GetByID(ctx, alice.ID)
	aliceCtx := domain.WithUser(ctx, alice)
	userRepoDir := filepath.Join(cfg.Storage.RepositoriesDir, alice.ID, "demo")
	if err := os.MkdirAll(userRepoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userRepoDir, "data.bin"), bytes.Repeat([]byte("x"), 80), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Attachments.Save(aliceCtx, "", "", "c.txt", bytes.NewReader(bytes.Repeat([]byte("y"), 40))); err == nil {
		t.Fatal("DEF-G7-012: attachment upload succeeded despite repositories + attachment exceeding MaxStorageBytes=100!")
	}
}

func TestFinalPatchBackupExcludesProviderCredentials(t *testing.T) {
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
	h, _ := security.HashPassword("backup-creds-secret-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", h, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	if _, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:           "CloudTest",
		Kind:           "cloud_api",
		ProviderPreset: "openai",
		BaseURL:        "https://api.openai.com/v1",
		ModelID:        "gpt-4o-mini",
		SecretValue:    "synthetic-api-token-for-backup-test",
	}); err != nil {
		t.Fatal(err)
	}

	bakPath := filepath.Join(dir, "backups", "default-backup.db")
	if err := application.Store.BackupSnapshot(ctx, bakPath); err != nil {
		t.Fatal(err)
	}

	bakStore, err := storage.Open(bakPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bakStore.Close()

	var credCnt int
	if err := bakStore.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM encrypted_credentials`).Scan(&credCnt); err != nil {
		t.Fatal(err)
	}
	if credCnt != 0 {
		t.Fatalf("Backup policy: expected 0 encrypted_credentials rows in default SQLite backup, got %d", credCnt)
	}
	var connCnt int
	var status string
	if err := bakStore.DB().QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MIN(status),'') FROM provider_connections`).Scan(&connCnt, &status); err != nil {
		t.Fatal(err)
	}
	if connCnt != 1 || status != "auth_required" {
		t.Fatalf("expected 1 provider_connections row with status=auth_required, got count=%d status=%q", connCnt, status)
	}
}
