package execution

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func initRepoForExecTest(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "src/app.txt")
	run("commit", "-m", "init")
	sha := run("rev-parse", "HEAD")
	return dir, sha
}

func TestWorktreeExecutionAndScopeVerification(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}
	// Allow unisolated fallback in CI/containers lacking bwrap/sandbox-exec when task explicitly allows it
	if security.DetectSandbox("auto") == "" {
		cfg.Execution.SandboxMode = "none"
		cfg.Execution.AllowUnisolated = true
	}

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	gitCli := git.NewClient()
	projSvc := projects.NewService(store, gitCli, nil, cfg.Storage.RepositoriesDir)
	aprSvc := approvals.NewService(store)
	taskSvc := tasks.NewService(store, aprSvc)
	agentMgr := agents.NewManager(store, nil)

	// Register deterministic mock CLI agent that writes inside allowed scope (src/app.txt)
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-writer",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'v2' > src/app.txt && echo 'agent done'"},
	})
	// Register out-of-scope mock CLI agent that modifies README.md outside allowed_scope=["src"]
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-rogue",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'rogue' > README.md"},
	})

	repoDir, baseSHA := initRepoForExecTest(t)
	ctx := context.Background()
	proj, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "ExecDemo",
		LocalPath: repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(cfg, taskSvc, aprSvc, projSvc, agentMgr, gitCli, nil, logger, security.NewRedactor())
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	defer runner.Wait()

	allowUniso := security.DetectSandbox("auto") == ""
	// 1. Happy path inside worktree, main repo stays untouched
	t1, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Update app.txt",
		Description:   "Write v2 to src/app.txt",
		AllowedScope:  []string{"src"},
		BaseCommitSHA: baseSHA,
		AssignedAgent: "mock-writer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t1.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}

	var doneT1 tasks.Task
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		doneT1, _ = taskSvc.Get(ctx, t1.ID)
		if doneT1.Status == domain.TaskCompleted || doneT1.Status == domain.TaskFailed || doneT1.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if doneT1.Status != domain.TaskCompleted {
		execs, _ := taskSvc.ListExecutions(ctx, t1.ID)
		t.Fatalf("expected task completed, got %s execs=%+v", doneT1.Status, execs)
	}
	// Verify original repo stayed clean at v1!
	origBytes, _ := os.ReadFile(filepath.Join(repoDir, "src", "app.txt"))
	if strings.TrimSpace(string(origBytes)) != "v1" {
		t.Fatalf("main repo was mutated! content=%q", string(origBytes))
	}

	// 2. Scope violation by rogue agent must block task
	t2, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Scope check",
		Description:   "Should fail scope check",
		AllowedScope:  []string{"src"},
		BaseCommitSHA: baseSHA,
		AssignedAgent: "mock-rogue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t2.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	var doneT2 tasks.Task
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		doneT2, _ = taskSvc.Get(ctx, t2.ID)
		if doneT2.Status == domain.TaskCompleted || doneT2.Status == domain.TaskFailed || doneT2.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if doneT2.Status != domain.TaskBlocked {
		t.Fatalf("expected out-of-scope edit to block task, got %s", doneT2.Status)
	}
	cancel()
}
