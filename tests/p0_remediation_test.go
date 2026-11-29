package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func TestP0CancelRunningTaskIDOR(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.SandboxMode = "none"
	cfg.Execution.AllowUnisolated = true
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer application.Close()

	ctx := context.Background()
	adminH, _ := security.HashPassword("admin-p0-secret-15")
	aliceH, _ := security.HashPassword("alice-p0-secret-15")
	bobH, _ := security.HashPassword("bob-p0-secret-15")
	admin, err := application.Users.CreateFirstAdmin(ctx, "admin", adminH, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := application.Users.CreateUser(ctx, "alice", domain.RoleUser, aliceH, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := application.Users.CreateUser(ctx, "bob", domain.RoleUser, bobH, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}

	aliceCtx := domain.WithUser(ctx, alice)
	bobCtx := domain.WithUser(ctx, bob)
	adminCtx := domain.WithUser(ctx, admin)

	// Slow mock LLM for Alice's Native Writer so the task stays in running state.
	started := make(chan struct{})
	release := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`))
	}))
	defer slowSrv.Close()
	defer close(release)

	conn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "slow-local",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             slowSrv.URL,
		ModelID:             "m",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", conn.ID, "m", ""); err != nil {
		t.Fatal(err)
	}

	proj, err := application.Projects.Register(aliceCtx, projects.RegisterInput{Name: "AliceP0", InitLocalDir: true})
	if err != nil {
		t.Fatal(err)
	}
	tsk, err := application.Tasks.CreateDraft(aliceCtx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Long Running Task",
		Description:   "Wait",
		AssignedAgent: "native",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Tasks.ApproveAndEnqueue(aliceCtx, tsk.ID, "alice", "go", true); err != nil {
		t.Fatal(err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	application.Runner.Start(runCtx)

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Alice's task to start running")
	}

	// Bob and Admin MUST NOT be able to cancel Alice's running task.
	if err := application.Runner.CancelTask(bobCtx, tsk.ID); err == nil {
		t.Fatal("DEF-G7-004 / NEW-G7-001: Bob was able to cancel Alice's running task!")
	}
	if err := application.Runner.CancelTask(adminCtx, tsk.ID); err == nil {
		t.Fatal("DEF-G7-004 / NEW-G7-001: Admin was able to cancel Alice's running task!")
	}
}

func TestP0NoGlobalFallbackOnEmptyUserID(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.SandboxMode = "none"
	cfg.Execution.AllowUnisolated = true

	var globalHits atomic.Int32
	globalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		globalHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"g","choices":[{"message":{"content":"GLOBAL_LEAK"},"finish_reason":"stop"}]}`))
	}))
	defer globalSrv.Close()

	t.Setenv("AKES_TEST_GLOBAL_KEY", "synthetic-global-placeholder")
	cfg.LLM.Chat = config.LLMProfile{
		Name:                "global",
		BaseURL:             globalSrv.URL,
		APIKeyEnv:           "AKES_TEST_GLOBAL_KEY",
		ModelID:             "g",
		AllowPrivateNetwork: true,
	}

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer application.Close()

	// Empty user_id in multi-user runtime MUST fail closed, never fall back to global m.Chat()!
	_, err = application.LLM.ResolveForRole(context.Background(), llm.RoleTarget{Role: "conversation"})
	if err == nil {
		t.Fatal("NEW-G7-002: ResolveForRole with empty user_id fell back to global config instead of failing closed")
	}
	_, err = application.LLM.ResolveForRole(context.Background(), llm.RoleTarget{Role: "memory"})
	if err == nil {
		t.Fatal("NEW-G7-002: ResolveForRole(memory) with empty user_id fell back to global config instead of failing closed")
	}
}

func TestP0LocalPathRevalidationOnTools(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer application.Close()

	ctx := context.Background()
	aliceH, _ := security.HashPassword("alice-p0-path-15")
	alice, err := application.Users.CreateFirstAdmin(ctx, "alice", aliceH, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	aliceCtx := domain.WithUser(ctx, alice)

	// Simulate a legacy or tampered project row pointing outside repositories/<user_id>.
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "host_secret.txt"), []byte("SECRET_OUTSIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj, err := application.Projects.Register(aliceCtx, projects.RegisterInput{Name: "Legit", InitLocalDir: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Store.DB().ExecContext(ctx, `UPDATE projects SET local_path = ? WHERE id = ?`, outsideDir, proj.ID); err != nil {
		t.Fatal(err)
	}

	res := application.Registry.Execute(aliceCtx, "fs.read", `{"project_id":"`+proj.ID+`","path":"host_secret.txt"}`)
	if res.OK {
		t.Fatalf("NEW-G7-005 / DEF-G7-001: fs.read bypassed local_path confinement and read %s", res.Output)
	}
}
