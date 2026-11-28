package execution

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func TestG1CorrectionLoopStagnationOscillationBudgetRecoveryAndLock(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}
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
	revStore := review.NewStore(store)
	critic := review.NewCritic(nil, revStore, security.NewRedactor())
	agentMgr := agents.NewManager(store, nil)

	repoDir, baseSHA := initRepoForExecTest(t)
	ctx := context.Background()
	proj, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "G1Loop",
		LocalPath: repoDir,
		Checks:    []projects.CheckDef{{Name: "ok", Tool: "true", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(cfg, taskSvc, aprSvc, projSvc, agentMgr, gitCli, nil, logger, security.NewRedactor())
	runner.SetCritic(critic)

	runCtx, cancel := context.WithCancel(ctx)
	defer runner.Wait()
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}

	allowUniso := security.DetectSandbox("auto") == ""
	waitDone := func(id string) tasks.Task {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := taskSvc.Get(ctx, id)
			if cur.Status == domain.TaskCompleted || cur.Status == domain.TaskFailed || cur.Status == domain.TaskBlocked || cur.Status == domain.TaskCancelled {
				return cur
			}
			time.Sleep(50 * time.Millisecond)
		}
		cur, _ := taskSvc.Get(ctx, id)
		return cur
	}
	parseMeta := func(prompt string) (taskID, specHash, revID string) {
		for _, line := range strings.Split(prompt, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "- task_id: "):
				taskID = strings.TrimPrefix(line, "- task_id: ")
			case strings.HasPrefix(line, "- spec_hash: "):
				specHash = strings.TrimPrefix(line, "- spec_hash: ")
			case strings.HasPrefix(line, "- revision_id: "):
				revID = strings.TrimPrefix(line, "- revision_id: ")
			}
		}
		return
	}

	// Scenario A (Logical defect -> Critic request_changes -> Correction packet -> Fix -> Approve)
	var stepPrompts []string
	var promptMu sync.Mutex
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-self-correct",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", `if [ -f src/fixed.flag ]; then echo 'v3-fixed' > src/app.txt; else touch src/fixed.flag && echo 'v2-buggy' > src/app.txt; fi`},
	})
	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			tid, sh, rid := parseMeta(req.Messages[1].Content)
			promptMu.Lock()
			stepPrompts = append(stepPrompts, req.Messages[1].Content)
			promptMu.Unlock()
			if strings.Contains(req.Messages[1].Content, "+v3-fixed") {
				b, _ := json.Marshal(review.ReviewResult{
					SchemaVersion: 1,
					TaskID:        tid,
					SpecHash:      sh,
					RevisionID:    rid,
					Decision:      review.DecisionApprove,
					Criteria: []review.CriterionEvaluation{
						{ID: "REQ-01", Status: review.CriterionPassed, Evidence: "v3-fixed present"},
						{ID: "AC-01", Status: review.CriterionPassed, Evidence: "check ok"},
					},
					Findings: []review.Finding{},
					Summary:  "Fixed on correction iteration",
				})
				return string(b), nil
			}
			b, _ := json.Marshal(review.ReviewResult{
				SchemaVersion: 1,
				TaskID:        tid,
				SpecHash:      sh,
				RevisionID:    rid,
				Decision:      review.DecisionRequestChanges,
				Criteria: []review.CriterionEvaluation{
					{ID: "REQ-01", Status: review.CriterionFailed, Evidence: "still v2-buggy"},
					{ID: "AC-01", Status: review.CriterionPassed, Evidence: "check ok"},
				},
				Findings: []review.Finding{
					{ID: "F-01", Severity: review.SeverityMajor, Path: "src/app.txt", Line: 1, Reason: "expected v3-fixed instead of v2-buggy", CriterionID: "REQ-01"},
				},
				Summary: "Buggy output v2-buggy",
			})
			return string(b), nil
		},
	})

	tLoop, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:          proj.ID,
		Title:              "Auto-correction happy path",
		Description:        "Fixes bug on correction 1",
		Requirements:       []string{"Write v3-fixed"},
		AcceptanceCriteria: []string{"Checks pass"},
		AllowedScope:       []string{"src"},
		BaseCommitSHA:      baseSHA,
		AssignedAgent:      "mock-self-correct",
		MaxCorrections:     3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tLoop.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	resLoop := waitDone(tLoop.ID)
	if resLoop.Status != domain.TaskCompleted || resLoop.CorrectionCount != 1 {
		t.Fatalf("expected TaskCompleted after 1 correction, got status=%s corr=%d summary=%s", resLoop.Status, resLoop.CorrectionCount, resLoop.Summary)
	}
	execsLoop, _ := taskSvc.ListExecutions(ctx, tLoop.ID)
	if len(execsLoop) != 2 {
		t.Fatalf("expected 2 execution attempts (initial + 1 correction), got %d", len(execsLoop))
	}

	// Scenario B (Budget exhaustion: writer always outputs unique patch each try, Critic always rejects)
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-changing-buggy",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", `date +%s%N > src/app.txt`},
	})
	var counter int
	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			counter++
			tid, sh, rid := parseMeta(req.Messages[1].Content)
			b, _ := json.Marshal(review.ReviewResult{
				SchemaVersion: 1,
				TaskID:        tid,
				SpecHash:      sh,
				RevisionID:    rid,
				Decision:      review.DecisionRequestChanges,
				Criteria: []review.CriterionEvaluation{
					{ID: "REQ-01", Status: review.CriterionFailed, Evidence: fmt.Sprintf("fail #%d", counter)},
				},
				Findings: []review.Finding{
					{ID: "F-01", Severity: review.SeverityMajor, Path: "src/app.txt", Reason: fmt.Sprintf("distinct reason #%d", counter), CriterionID: "REQ-01"},
				},
				Summary: fmt.Sprintf("Still broken #%d", counter),
			})
			return string(b), nil
		},
	})
	tBudget, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:      proj.ID,
		Title:          "Budget exhaust test",
		Description:    "Must stop cleanly at max_corrections=2",
		Requirements:   []string{"REQ-01: Must satisfy Critic"},
		AllowedScope:   []string{"src"},
		BaseCommitSHA:  baseSHA,
		AssignedAgent:  "mock-changing-buggy",
		MaxCorrections: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tBudget.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	resBudget := waitDone(tBudget.ID)
	if resBudget.Status != domain.TaskBlocked || resBudget.CorrectionCount != 2 {
		t.Fatalf("expected TaskBlocked with correction_count=2 on budget exhaustion, got status=%s corr=%d", resBudget.Status, resBudget.CorrectionCount)
	}

	// Scenario C (A->B->A Oscillation unit test + Repeated finding test)
	stag := &StagnationTracker{}
	if _, ok := stag.ObservePatch("sha256:A"); !ok {
		t.Fatal("first patch should pass")
	}
	if _, ok := stag.ObservePatch("sha256:B"); !ok {
		t.Fatal("second different patch should pass")
	}
	if reason, ok := stag.ObservePatch("sha256:A"); ok || !strings.Contains(reason, "oscillation") {
		t.Fatalf("expected oscillation detected on A->B->A, got ok=%v reason=%q", ok, reason)
	}
	if reason, ok := stag.ObserveFindings([]review.Finding{{ID: "F-1", Severity: review.SeverityMajor, Path: "a.go", Reason: "same bug"}}); !ok {
		t.Fatalf("first finding set should pass: %s", reason)
	}
	if reason, ok := stag.ObserveFindings([]review.Finding{{ID: "F-2", Severity: review.SeverityMajor, Path: "a.go", Reason: "same bug"}}); ok || !strings.Contains(reason, "repeated") {
		t.Fatalf("expected repeated identical finding detected, got ok=%v reason=%q", ok, reason)
	}

	// Scenario D (Single-writer workspace lock blocks concurrent double writer)
	ws := filepath.Join(cfg.Storage.WorkspacesDir, "lock-test")
	if !runner.acquireWriterLock(ws) {
		t.Fatal("expected initial acquireWriterLock to succeed")
	}
	if runner.acquireWriterLock(ws) {
		t.Fatal("expected second concurrent acquireWriterLock on same workspace to fail")
	}
	runner.releaseWriterLock(ws)
	if !runner.acquireWriterLock(ws) {
		t.Fatal("expected acquireWriterLock after release to succeed")
	}
	runner.releaseWriterLock(ws)

	// Scenario E (Crash recovery + Switch Executor preserves spec_hash, worktree, diff, and correction count, then resumes cleanly)
	tCrash, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:      proj.ID,
		Title:          "Crash recovery mid-correction",
		Description:    "RecoverInterrupted + SwitchExecutor -> resumes on new agent",
		Requirements:   []string{"REQ-01: Must satisfy Critic"},
		AllowedScope:   []string{"src"},
		BaseCommitSHA:  baseSHA,
		AssignedAgent:  "mock-changing-buggy",
		MaxCorrections: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tCrash.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	resCrashPrior := waitDone(tCrash.ID)
	// Even if stopped via budget/repetition or simulated crash mid-running: simulate running interruption
	_, _ = store.DB().ExecContext(ctx, `UPDATE tasks SET status = 'running' WHERE id = ?`, tCrash.ID)
	nRec, err := taskSvc.RecoverInterrupted(ctx)
	if err != nil || nRec != 1 {
		t.Fatalf("expected 1 interrupted task recovered, got n=%d err=%v", nRec, err)
	}
	switched, err := taskSvc.SwitchExecutor(ctx, tCrash.ID, "mock-self-correct")
	if err != nil {
		t.Fatalf("SwitchExecutor failed: %v", err)
	}
	if switched.SpecHash != tCrash.SpecHash || switched.WorktreePath != resCrashPrior.WorktreePath || switched.Status != domain.TaskAwaitingApproval {
		t.Fatalf("SwitchExecutor did not preserve context cleanly: %+v", switched)
	}
	cancel()
}
