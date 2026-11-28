package execution

import (
	"context"
	"encoding/json"
	"strings"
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

type scriptedCriticProvider struct {
	fn func(ctx context.Context, req llm.ChatRequest) (string, error)
}

func (s *scriptedCriticProvider) Profile() config.LLMProfile {
	return config.LLMProfile{ModelID: "scripted-critic"}
}

func (s *scriptedCriticProvider) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	out, err := s.fn(ctx, req)
	return llm.ChatResponse{
		Model:        "scripted-critic",
		Content:      out,
		FinishReason: "stop",
		Usage:        llm.Usage{TotalTokens: 120},
	}, err
}

func (s *scriptedCriticProvider) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.StreamDelta)) (llm.ChatResponse, error) {
	return s.Chat(ctx, req)
}

func TestProjectChecksAllowlistAndCriticGate(t *testing.T) {
	// 1. Disallow shell / path traversal in ValidateCheckDefs
	if err := projects.ValidateCheckDefs([]projects.CheckDef{{Name: "bad", Tool: "sh", Args: []string{"-c", "id"}}}); err == nil {
		t.Fatalf("expected non-allowlisted shell tool 'sh' to fail validation")
	}
	if err := projects.ValidateCheckDefs([]projects.CheckDef{{Name: "esc", Tool: "true", WorkingDir: "../outside"}}); err == nil {
		t.Fatalf("expected escaping working_dir to fail validation")
	}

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
	agentMgr.Register(agents.GenericAdapter{
		AgentName: "mock-writer",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'v2' > src/app.txt"},
	})

	repoDir, baseSHA := initRepoForExecTest(t)
	ctx := context.Background()

	// Project with failing required check ("false") -> execution MUST fail even if agent exits 0
	projFail, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "ChecksFail",
		LocalPath: repoDir,
		Checks: []projects.CheckDef{
			{Name: "unit_fail", Tool: "false", Required: true},
		},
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
	tFailChk, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:          projFail.ID,
		Title:              "Failing check test",
		Description:        "Check must block completion",
		Requirements:       []string{"REQ-01: Update app"},
		AcceptanceCriteria: []string{"AC-01: Checks pass"},
		AllowedScope:       []string{"src"},
		BaseCommitSHA:      baseSHA,
		AssignedAgent:      "mock-writer",
		MaxCorrections:     -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tFailChk.ID, "admin", "ok", allowUniso); err != nil {
		t.Fatal(err)
	}

	waitDone := func(id string) tasks.Task {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			cur, _ := taskSvc.Get(ctx, id)
			if cur.Status == domain.TaskCompleted || cur.Status == domain.TaskFailed || cur.Status == domain.TaskBlocked {
				return cur
			}
			time.Sleep(50 * time.Millisecond)
		}
		cur, _ := taskSvc.Get(ctx, id)
		return cur
	}

	resFailChk := waitDone(tFailChk.ID)
	if resFailChk.Status != domain.TaskFailed {
		t.Fatalf("expected TaskFailed when required project check fails, got %s", resFailChk.Status)
	}

	// Update project checks to passing ("true") and test Critic request_changes vs approve
	if err := projSvc.UpdateChecks(ctx, projFail.ID, []projects.CheckDef{
		{Name: "unit_pass", Tool: "true", Required: true},
	}); err != nil {
		t.Fatal(err)
	}

	extractMeta := func(prompt string) (taskID, specHash, revID string) {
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
		return taskID, specHash, revID
	}

	// Critic rejects with request_changes -> task MUST block and approved_revision_id MUST stay empty
	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			tid, sh, rid := extractMeta(req.Messages[1].Content)
			payload, _ := json.Marshal(review.ReviewResult{
				SchemaVersion: 1,
				TaskID:        tid,
				SpecHash:      sh,
				RevisionID:    rid,
				Decision:      review.DecisionRequestChanges,
				Criteria: []review.CriterionEvaluation{
					{ID: "REQ-01", Status: review.CriterionFailed, Evidence: "incomplete logic"},
					{ID: "AC-01", Status: review.CriterionPassed, Evidence: "check passed"},
				},
				Findings: []review.Finding{
					{ID: "F-01", Severity: review.SeverityMajor, Path: "src/app.txt", Line: 1, Reason: "missing edge guard", CriterionID: "REQ-01"},
				},
				Summary: "Needs edge guard",
			})
			return string(payload), nil
		},
	})

	tReject, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:          projFail.ID,
		Title:              "Critic reject test",
		Description:        "Critic must reject completion",
		Requirements:       []string{"REQ-01: Update app"},
		AcceptanceCriteria: []string{"AC-01: Checks pass"},
		AllowedScope:       []string{"src"},
		BaseCommitSHA:      baseSHA,
		AssignedAgent:      "mock-writer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tReject.ID, "admin", "ok", allowUniso); err != nil {
		t.Fatal(err)
	}
	resReject := waitDone(tReject.ID)
	if resReject.Status != domain.TaskBlocked || resReject.ApprovedRevisionID != "" {
		t.Fatalf("expected TaskBlocked with empty approved_revision_id on Critic rejection, got status=%s approved=%q", resReject.Status, resReject.ApprovedRevisionID)
	}

	// Critic approves when checks pass -> task completes and persists approved_revision_id
	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			tid, sh, rid := extractMeta(req.Messages[1].Content)
			payload, _ := json.Marshal(review.ReviewResult{
				SchemaVersion: 1,
				TaskID:        tid,
				SpecHash:      sh,
				RevisionID:    rid,
				Decision:      review.DecisionApprove,
				Criteria: []review.CriterionEvaluation{
					{ID: "REQ-01", Status: review.CriterionPassed, Evidence: "verified in patch"},
					{ID: "AC-01", Status: review.CriterionPassed, Evidence: "unit_pass exited 0"},
				},
				Findings: []review.Finding{},
				Summary:  "LGTM",
			})
			return string(payload), nil
		},
	})

	tApprove, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:          projFail.ID,
		Title:              "Critic approve test",
		Description:        "Critic approves matching revision",
		Requirements:       []string{"REQ-01: Update app"},
		AcceptanceCriteria: []string{"AC-01: Checks pass"},
		AllowedScope:       []string{"src"},
		BaseCommitSHA:      baseSHA,
		AssignedAgent:      "mock-writer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tApprove.ID, "admin", "ok", allowUniso); err != nil {
		t.Fatal(err)
	}
	resApprove := waitDone(tApprove.ID)
	if resApprove.Status != domain.TaskCompleted || resApprove.ApprovedRevisionID == "" {
		t.Fatalf("expected TaskCompleted with approved_revision_id set, got status=%s approved=%q summary=%s", resApprove.Status, resApprove.ApprovedRevisionID, resApprove.Summary)
	}
	cancel()
}
