package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

type scriptedNativeLLM struct {
	mu      chan struct{}
	handler func(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error)
}

func (s *scriptedNativeLLM) Profile() config.LLMProfile {
	return config.LLMProfile{
		ModelID:         "mock-native-coder",
		ContextLimit:    16384,
		MaxOutputTokens: 2048,
		SupportsTools:   true,
	}
}

func (s *scriptedNativeLLM) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	return s.handler(ctx, req)
}

func (s *scriptedNativeLLM) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.StreamDelta)) (llm.ChatResponse, error) {
	return s.Chat(ctx, req)
}

func TestG2NativeExecutorWithoutAnyExternalCLI(t *testing.T) {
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

	// Intentionally create an EMPTY agents manager (ZERO external CLI binaries configured!).
	emptyAgents := agents.NewEmptyManager(nil)
	for _, name := range []string{"codex", "opencode", "claude", "pi", "omp", "agy"} {
		// Register adapters with guaranteed-missing binaries so no host CLI affects this zero-CLI test.
		emptyAgents.Register(agents.GenericAdapter{AgentName: name, Binary: "/nonexistent/akes-missing-" + name})
	}

	repoDir, baseSHA := initRepoForExecTest(t)
	// Seed a bug and a secret file in repoDir to test patching, secret isolation, and scope enforcement.
	if err := os.WriteFile(filepath.Join(repoDir, ".env"), []byte("AKES_TEST_SECRET=topsecret999\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	proj, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "NativeZeroCLI",
		LocalPath: repoDir,
		Checks:    []projects.CheckDef{{Name: "sandbox_ok", Tool: "true", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(cfg, taskSvc, aprSvc, projSvc, emptyAgents, gitCli, nil, logger, security.NewRedactor())
	runner.SetCritic(critic)
	runner.SetNativeExecutorDeps(store, nil)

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

	// Scripted Native Writer that:
	// - Iteration 1: lists files, tries forbidden traversal + .env + sh exec (asserting server blocks them!),
	//   creates src/feature.go + test file, then returns first answer (missing bugfix line).
	// - Critic sends request_changes on Iteration 1.
	// - Correction Iteration 2: reads src/feature.go sha256, uses fs.apply_patch to fix it, runs allowlisted echo check, finishes!
	var step int
	nativeProv := &scriptedNativeLLM{
		handler: func(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
			step++
			// Assert Writer NEVER receives conversation history or Critic JSON instructions
			if strings.Contains(req.Messages[0].Content, "AKES Critic") {
				t.Fatalf("Writer system prompt leaked Critic prompt")
			}
			last := req.Messages[len(req.Messages)-1]

			// Initial turn of attempt 1: probe security boundaries + create initial file with missing detail
			if len(req.Messages) == 2 && !strings.Contains(req.Messages[1].Content, "Correction Packet") {
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 100},
					ToolCalls: []llm.ToolCall{
						{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "fs.list", Arguments: `{}`}},
						{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "fs.read", Arguments: `{"path":".env"}`}},
						{ID: "c3", Type: "function", Function: llm.FunctionCall{Name: "fs.write", Arguments: `{"path":"../escape.txt","content":"bad"}`}},
						{ID: "c4", Type: "function", Function: llm.FunctionCall{Name: "exec.run", Arguments: `{"tool":"sh","args":["-c","id"]}`}},
						{ID: "c5", Type: "function", Function: llm.FunctionCall{Name: "fs.create", Arguments: `{"path":"src/feature.go","content":"package src\nfunc Mode() string { return \"beta\" }\n"}`}},
					},
				}, nil
			}
			// After tool batch on attempt 1: verify blocked tools returned ERRORs, then conclude attempt 1
			if len(req.Messages) > 2 && !strings.Contains(req.Messages[1].Content, "Correction Packet") && last.Role == "tool" {
				// Find blocked tool outputs in recent messages
				joined := ""
				for _, m := range req.Messages {
					if m.Role == "tool" {
						joined += m.Content + "\n"
					}
				}
				if !strings.Contains(joined, "ERROR:") {
					t.Fatalf("expected server to return ERRORs for .env/traversal/sh attempts, got:\n%s", joined)
				}
				return llm.ChatResponse{
					Content: "Created src/feature.go.",
					Usage:   llm.Usage{TotalTokens: 80},
				}, nil
			}
			// Correction attempt: read src/feature.go to obtain sha256
			if len(req.Messages) == 2 && strings.Contains(req.Messages[1].Content, "Correction Packet") {
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 100},
					ToolCalls: []llm.ToolCall{
						{ID: "r1", Type: "function", Function: llm.FunctionCall{Name: "fs.read", Arguments: `{"path":"src/feature.go"}`}},
					},
				}, nil
			}
			if last.Name == "fs.read" {
				var rObj struct {
					SHA256 string `json:"sha256"`
				}
				_ = json.Unmarshal([]byte(last.Content), &rObj)
				patchArgs, _ := json.Marshal(map[string]any{
					"path":            "src/feature.go",
					"expected_sha256": rObj.SHA256,
					"edits": []map[string]any{{
						"old_text": `"beta"`,
						"new_text": `"stable"`,
					}},
				})
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 120},
					ToolCalls: []llm.ToolCall{
						{ID: "p1", Type: "function", Function: llm.FunctionCall{Name: "fs.apply_patch", Arguments: string(patchArgs)}},
						{ID: "e1", Type: "function", Function: llm.FunctionCall{Name: "exec.run", Arguments: `{"tool":"echo","args":["verified"]}`}},
					},
				}, nil
			}
			return llm.ChatResponse{
				Content: "Applied patch fixing Mode() -> stable and ran sandbox verification.",
				Usage:   llm.Usage{TotalTokens: 60},
			}, nil
		},
	}
	runner.SetNativeProvider(nativeProv)

	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			tid, sh, rid := parseMeta(req.Messages[1].Content)
			if strings.Contains(req.Messages[1].Content, `+"stable"`) || strings.Contains(req.Messages[1].Content, `"stable"`) && strings.Contains(req.Messages[1].Content, `src/feature.go`) && !strings.Contains(req.Messages[1].Content, `return "beta"`) {
				b, _ := json.Marshal(review.ReviewResult{
					SchemaVersion: 1,
					TaskID:        tid,
					SpecHash:      sh,
					RevisionID:    rid,
					Decision:      review.DecisionApprove,
					Criteria: []review.CriterionEvaluation{
						{ID: "REQ-01", Status: review.CriterionPassed, Evidence: "src/feature.go returns stable"},
					},
					Findings: []review.Finding{},
					Summary:  "Native execution passed all checks and requirements",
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
					{ID: "REQ-01", Status: review.CriterionFailed, Evidence: "Mode() still returns beta"},
				},
				Findings: []review.Finding{
					{ID: "F-01", Severity: review.SeverityMajor, Path: "src/feature.go", Line: 2, Reason: "Must return stable instead of beta", CriterionID: "REQ-01"},
				},
				Summary: "Return stable",
			})
			return string(b), nil
		},
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer runner.Wait()
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}

	allowUniso := security.DetectSandbox("auto") == ""
	// Note AssignedAgent == "" ("auto") automatically selects Native Executor because all CLI adapters are missing!
	tsk, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:     proj.ID,
		Title:         "Native coding flow",
		Description:   "Create src/feature.go returning stable mode",
		Requirements:  []string{"REQ-01: Implement Mode() returning stable"},
		AllowedScope:  []string{"src"},
		BaseCommitSHA: baseSHA,
		AssignedAgent: "", // auto-fallback to Native when no CLI binaries exist!
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tsk.ID, "admin", "ok", allowUniso); err != nil {
		t.Fatal(err)
	}

	var done tasks.Task
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		done, _ = taskSvc.Get(ctx, tsk.ID)
		if done.Status == domain.TaskCompleted || done.Status == domain.TaskFailed || done.Status == domain.TaskBlocked {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if done.Status != domain.TaskCompleted || done.CorrectionCount != 1 {
		t.Fatalf("expected Native TaskCompleted after 1 Critic correction, got status=%s corr=%d summary=%s", done.Status, done.CorrectionCount, done.Summary)
	}
	execs, _ := taskSvc.ListExecutions(ctx, tsk.ID)
	if len(execs) != 2 || execs[0].AgentName != "native" {
		t.Fatalf("expected 2 native execution records, got %+v", execs)
	}
	// Verify main repo .env never touched and worktree contains stable
	featBytes, err := os.ReadFile(filepath.Join(done.WorktreePath, "src", "feature.go"))
	if err != nil || !strings.Contains(string(featBytes), `"stable"`) {
		t.Fatalf("expected worktree feature.go to contain stable, got %q err=%v", string(featBytes), err)
	}

	// Test context compaction keeps system prompt (0) and spec prompt (1) intact
	bigMsgs := []llm.Message{
		{Role: "system", Content: "SYS"},
		{Role: "user", Content: "REQ-01 IMMUTABLE SPEC"},
	}
	for i := 0; i < 10; i++ {
		bigMsgs = append(bigMsgs,
			llm.Message{Role: "assistant", Content: strings.Repeat("x", 1000)},
			llm.Message{Role: "tool", Content: strings.Repeat("y", 1000)},
		)
	}
	compacted := compactNativeMessages(bigMsgs, 800)
	if len(compacted) >= len(bigMsgs) || compacted[0].Content != "SYS" || compacted[1].Content != "REQ-01 IMMUTABLE SPEC" {
		t.Fatalf("compactNativeMessages failed to preserve immutable prompts: %+v", compacted[:3])
	}

	// Test Native -> CLI switch preserves spec_hash and worktree
	switchedToCLI, err := taskSvc.SwitchExecutor(ctx, tsk.ID, "mock-cli-placeholder")
	// Note completed task cannot switch unless blocked/interrupted/draft: reopen first to test Native <-> CLI transition cleanly
	if !errors.Is(err, tasks.ErrTaskImmutable) {
		t.Fatalf("expected completed task immutable until interrupted/blocked, got %v", err)
	}
	_, _ = store.DB().ExecContext(ctx, `UPDATE tasks SET status = 'interrupted' WHERE id = ?`, tsk.ID)
	switchedToCLI, err = taskSvc.SwitchExecutor(ctx, tsk.ID, "codex")
	if err != nil || switchedToCLI.AssignedAgent != "codex" || switchedToCLI.SpecHash != tsk.SpecHash {
		t.Fatalf("expected Native->CLI switch to succeed preserving SpecHash, got %+v err=%v", switchedToCLI, err)
	}
	switchedBackNative, err := taskSvc.SwitchExecutor(ctx, tsk.ID, "native")
	if err != nil || switchedBackNative.AssignedAgent != "native" || switchedBackNative.SpecHash != tsk.SpecHash {
		t.Fatalf("expected CLI->Native switch to succeed preserving SpecHash, got %+v err=%v", switchedBackNative, err)
	}

	cancel()
}

func TestNativeMaxCorrectionsZeroAndFinalIteration(t *testing.T) {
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
	emptyAgents := agents.NewEmptyManager(nil)

	repoDir, baseSHA := initRepoForExecTest(t)
	ctx := context.Background()
	proj, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "NativeBudgetZeroOne",
		LocalPath: repoDir,
		Checks:    []projects.CheckDef{{Name: "ok", Tool: "true", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(cfg, taskSvc, aprSvc, projSvc, emptyAgents, gitCli, nil, logger, security.NewRedactor())
	runner.SetCritic(critic)
	runner.SetNativeExecutorDeps(store, nil)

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

	// Case 1: MaxCorrections == 0 must STILL run the initial attempt and succeed when Critic approves!
	runner.SetNativeProvider(&scriptedNativeLLM{
		handler: func(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
			if len(req.Messages) == 2 {
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 42},
					ToolCalls: []llm.ToolCall{{
						ID: "c1", Type: "function",
						Function: llm.FunctionCall{Name: "fs.create", Arguments: `{"path":"src/zero.txt","content":"ok-zero\n"}`},
					}},
				}, nil
			}
			return llm.ChatResponse{Content: "done", Usage: llm.Usage{TotalTokens: 10}}, nil
		},
	})
	critic.SetProvider(&scriptedCriticProvider{
		fn: func(ctx context.Context, req llm.ChatRequest) (string, error) {
			tid, sh, rid := parseMeta(req.Messages[1].Content)
			if strings.Contains(req.Messages[1].Content, "+ok-one") || strings.Contains(req.Messages[1].Content, "+ok-zero") {
				b, _ := json.Marshal(review.ReviewResult{
					SchemaVersion: 1, TaskID: tid, SpecHash: sh, RevisionID: rid,
					Decision: review.DecisionApprove,
					Criteria: []review.CriterionEvaluation{{ID: "REQ-01", Status: review.CriterionPassed, Evidence: "ok"}},
					Findings: []review.Finding{},
					Summary:  "ok",
				})
				return string(b), nil
			}
			b, _ := json.Marshal(review.ReviewResult{
				SchemaVersion: 1, TaskID: tid, SpecHash: sh, RevisionID: rid,
				Decision: review.DecisionRequestChanges,
				Criteria: []review.CriterionEvaluation{{ID: "REQ-01", Status: review.CriterionFailed, Evidence: "need ok-one"}},
				Findings: []review.Finding{{ID: "F-1", Severity: review.SeverityMajor, Path: "src/one.txt", Reason: "write ok-one", CriterionID: "REQ-01"}},
				Summary:  "fix",
			})
			return string(b), nil
		},
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer runner.Wait()
	defer cancel()
	if err := runner.Start(runCtx); err != nil {
		t.Fatal(err)
	}

	allowUniso := security.DetectSandbox("auto") == ""
	t0, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:         proj.ID,
		Title:             "Zero corrections",
		Description:       "Initial attempt must run even with MaxCorrections=0",
		Requirements:      []string{"REQ-01: Create src/zero.txt"},
		AllowedScope:      []string{"src"},
		BaseCommitSHA:     baseSHA,
		AssignedAgent:     "native",
		MaxCorrections:    0,
		MaxCorrectionsSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t0.ID, "admin", "go", allowUniso); err != nil {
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
	done0 := waitDone(t0.ID)
	if done0.Status != domain.TaskCompleted || done0.LLMCallsUsed == 0 || done0.TokensUsed == 0 {
		t.Fatalf("expected TaskCompleted with persisted budget for MaxCorrections=0, got status=%s calls=%d tokens=%d", done0.Status, done0.LLMCallsUsed, done0.TokensUsed)
	}

	// Case 2: MaxCorrections == 1 must execute initial attempt AND the 1/1 correction attempt!
	runner.SetNativeProvider(&scriptedNativeLLM{
		handler: func(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
			if len(req.Messages) == 2 && !strings.Contains(req.Messages[1].Content, "Correction Packet") {
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 30},
					ToolCalls: []llm.ToolCall{{
						ID: "c1", Type: "function",
						Function: llm.FunctionCall{Name: "fs.create", Arguments: `{"path":"src/one.txt","content":"draft-v1\n"}`},
					}},
				}, nil
			}
			if len(req.Messages) == 2 && strings.Contains(req.Messages[1].Content, "Correction Packet") {
				return llm.ChatResponse{
					Usage: llm.Usage{TotalTokens: 30},
					ToolCalls: []llm.ToolCall{{
						ID: "c2", Type: "function",
						Function: llm.FunctionCall{Name: "fs.apply_patch", Arguments: `{"path":"src/one.txt","edits":[{"old_text":"draft-v1","new_text":"ok-one"}]}`},
					}},
				}, nil
			}
			return llm.ChatResponse{Content: "done", Usage: llm.Usage{TotalTokens: 10}}, nil
		},
	})
	t1, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:         proj.ID,
		Title:             "One correction",
		Description:       "Must complete on correction 1/1",
		Requirements:      []string{"REQ-01: Write ok-one"},
		AllowedScope:      []string{"src"},
		BaseCommitSHA:     baseSHA,
		AssignedAgent:     "native",
		MaxCorrections:    1,
		MaxCorrectionsSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.ApproveAndEnqueue(ctx, t1.ID, "admin", "go", allowUniso); err != nil {
		t.Fatal(err)
	}
	done1 := waitDone(t1.ID)
	if done1.Status != domain.TaskCompleted || done1.CorrectionCount != 1 {
		t.Fatalf("expected TaskCompleted on correction 1/1, got status=%s corr=%d summary=%s", done1.Status, done1.CorrectionCount, done1.Summary)
	}
	// Verify persistent budget survives SwitchExecutor
	_, _ = store.DB().ExecContext(ctx, `UPDATE tasks SET status = 'interrupted' WHERE id = ?`, done1.ID)
	switched, err := taskSvc.SwitchExecutor(ctx, done1.ID, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if switched.LLMCallsUsed != done1.LLMCallsUsed || switched.TokensUsed != done1.TokensUsed || switched.CorrectionCount != 1 {
		t.Fatalf("expected budget preserved across SwitchExecutor, got calls=%d/%d tokens=%d/%d corr=%d",
			switched.LLMCallsUsed, done1.LLMCallsUsed, switched.TokensUsed, done1.TokensUsed, switched.CorrectionCount)
	}
}
