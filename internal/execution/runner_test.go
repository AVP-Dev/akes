package execution

import (
	"context"
	"errors"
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
	run("config", "user.name", "Tester")
	run("config", "user.email", "test@example.com")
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
	defer runner.Wait()
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}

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

	// 3. Agent exiting 0 with no workspace changes must NOT mark completed (EX-04)
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-noop",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'did nothing'"},
	})
	t3, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Noop check",
		Description:   "Exits 0 without changing files",
		BaseCommitSHA: baseSHA,
		AssignedAgent: "mock-noop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t3.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	var doneT3 tasks.Task
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		doneT3, _ = taskSvc.Get(ctx, t3.ID)
		if doneT3.Status == domain.TaskCompleted || doneT3.Status == domain.TaskFailed || doneT3.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if doneT3.Status != domain.TaskFailed {
		t.Fatalf("expected noop run to fail instead of false completed, got %s", doneT3.Status)
	}

	// 4. Untracked new file created by agent must appear in diff (EX-04)
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-untracked",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'new file content' > src/new_helper.go"},
	})
	t4, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Untracked file check",
		Description:   "Creates new untracked file",
		AllowedScope:  []string{"src"},
		BaseCommitSHA: baseSHA,
		AssignedAgent: "mock-untracked",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t4.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	var doneT4 tasks.Task
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		doneT4, _ = taskSvc.Get(ctx, t4.ID)
		if doneT4.Status == domain.TaskCompleted || doneT4.Status == domain.TaskFailed || doneT4.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if doneT4.Status != domain.TaskCompleted {
		t.Fatalf("expected untracked file task completed, got %s", doneT4.Status)
	}
	execs4, _ := taskSvc.ListExecutions(ctx, t4.ID)
	if len(execs4) == 0 || execs4[0].DiffPath == "" {
		t.Fatalf("expected diff file for untracked file, got %+v", execs4)
	}
	diffBytes, _ := os.ReadFile(execs4[0].DiffPath)
	if !strings.Contains(string(diffBytes), "new file content") {
		t.Fatalf("expected untracked file content in diff, got %q", string(diffBytes))
	}

	// 5. Unborn repo (0 commits) must be diagnosed cleanly (EX-02)
	unbornDir := t.TempDir()
	cmdInit := exec.Command("git", "init", "-b", "main")
	cmdInit.Dir = unbornDir
	if out, iErr := cmdInit.CombinedOutput(); iErr != nil {
		t.Fatalf("git init unborn: %v (%s)", iErr, out)
	}
	unbornProj, err := projSvc.Register(ctx, projects.RegisterInput{Name: "UnbornDemo", LocalPath: unbornDir})
	if err != nil {
		t.Fatal(err)
	}
	t5, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     unbornProj.ID,
		Title:         "Unborn test",
		Description:   "Should fail clearly on unborn repo",
		AssignedAgent: "mock-writer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t5.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	var doneT5 tasks.Task
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		doneT5, _ = taskSvc.Get(ctx, t5.ID)
		if doneT5.Status == domain.TaskCompleted || doneT5.Status == domain.TaskFailed || doneT5.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if doneT5.Status != domain.TaskBlocked {
		t.Fatalf("expected unborn repo task to block cleanly, got %s", doneT5.Status)
	}

	// 6. Cancel running task must terminate process group promptly without hanging (SEC-08/EX-05)
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-sleeper",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "sleep 30 & wait"},
	})
	t6, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Cancel sleeper",
		Description:   "Must terminate child process group on cancel",
		BaseCommitSHA: baseSHA,
		AssignedAgent: "mock-sleeper",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t6.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		exList, _ := taskSvc.ListExecutions(ctx, t6.ID)
		if len(exList) > 0 && exList[0].PID > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := runner.CancelTask(ctx, t6.ID); err != nil {
		t.Fatalf("CancelTask failed: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	var doneT6 tasks.Task
	for time.Now().Before(deadline) {
		doneT6, _ = taskSvc.Get(ctx, t6.ID)
		if doneT6.Status == domain.TaskCancelled {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if doneT6.Status != domain.TaskCancelled {
		t.Fatalf("expected cancelled status after CancelTask, got %s", doneT6.Status)
	}

	// 7. Revision binding & tamper detection before PublishTask (G1.1)
	bareOrigin := t.TempDir()
	initBare := exec.Command("git", "init", "--bare", bareOrigin)
	if out, bErr := initBare.CombinedOutput(); bErr != nil {
		t.Fatalf("git init --bare: %v (%s)", bErr, out)
	}
	setOrigin := exec.Command("git", "remote", "add", "origin", bareOrigin)
	setOrigin.Dir = repoDir
	if out, rErr := setOrigin.CombinedOutput(); rErr != nil {
		t.Fatalf("git remote add origin: %v (%s)", rErr, out)
	}

	execs1, _ := taskSvc.ListExecutions(ctx, t1.ID)
	if len(execs1) == 0 || !strings.HasPrefix(execs1[0].RevisionID, "sha256:") || !strings.HasPrefix(execs1[0].PatchSHA256, "sha256:") {
		t.Fatalf("expected execution to persist revision_id and patch_sha256, got %+v", execs1)
	}
	if doneT1.LatestRevisionID != execs1[0].RevisionID || doneT1.ApprovedRevisionID != execs1[0].RevisionID {
		t.Fatalf("expected task revision fields (%s), got latest=%q approved=%q", execs1[0].RevisionID, doneT1.LatestRevisionID, doneT1.ApprovedRevisionID)
	}

	// Tamper with worktree after verification -> PublishTask MUST fail closed with ErrRevisionMismatch
	if err := os.WriteFile(filepath.Join(doneT1.WorktreePath, "src", "app.txt"), []byte("tampered-after-verify\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.PublishTask(ctx, t1.ID, "admin", "feat: publish", false, "", ""); !errors.Is(err, git.ErrRevisionMismatch) {
		t.Fatalf("expected ErrRevisionMismatch when publishing mutated worktree, got %v", err)
	}

	// Untampered task (t4) publishes cleanly to local bare origin when revision matches
	if _, err := runner.PublishTask(ctx, t4.ID, "admin", "feat: add helper", false, "", ""); err != nil {
		t.Fatalf("expected PublishTask on matching revision to succeed, got %v", err)
	}

	cancel()
}
