package review

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
)

type mockCriticLLM struct {
	responses []string
	calls     int
	lastMsgs  []llm.Message
}

func (m *mockCriticLLM) Profile() config.LLMProfile {
	return config.LLMProfile{ModelID: "mock-critic"}
}

func (m *mockCriticLLM) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	m.lastMsgs = req.Messages
	idx := m.calls
	if idx >= len(m.responses) {
		idx = len(m.responses) - 1
	}
	m.calls++
	return llm.ChatResponse{
		Model:        "mock-critic",
		Content:      m.responses[idx],
		FinishReason: "stop",
		Usage:        llm.Usage{TotalTokens: 150},
	}, nil
}

func (m *mockCriticLLM) Stream(ctx context.Context, req llm.ChatRequest, onDelta func(llm.StreamDelta)) (llm.ChatResponse, error) {
	return m.Chat(ctx, req)
}

func TestValidateReviewJSONStrictContractAndGates(t *testing.T) {
	baseIn := ValidationInput{
		TaskID:              "tsk_1",
		SpecHash:            "spec_abc",
		RevisionID:          "sha256:rev1",
		RequiredCriteriaIDs: []string{"REQ-01", "AC-01"},
		ChangedPaths:        []string{"internal/auth/login.go"},
		AllowedScope:        []string{"internal/auth"},
		DeterministicPassed: true,
	}

	// 1. Valid approval covering all mandatory criteria
	validRaw := `{
		"schema_version": 1,
		"task_id": "tsk_1",
		"spec_hash": "spec_abc",
		"revision_id": "sha256:rev1",
		"decision": "approve",
		"criteria": [
			{"id": "REQ-01", "status": "passed", "evidence": "Implemented expiry check in login.go"},
			{"id": "AC-01", "status": "passed", "evidence": "check:go_test exited 0"}
		],
		"findings": [
			{"id": "F-01", "severity": "minor", "path": "cmd/akes/main.go", "line": 12, "reason": "Unrelated style improvement"}
		],
		"summary": "All requirements satisfied."
	}`
	val, err := ValidateReviewJSON(validRaw, baseIn)
	if err != nil {
		t.Fatalf("expected valid review to pass: %v", err)
	}
	if len(val.ActiveFindings) != 0 || len(val.BacklogNotes) != 1 {
		t.Fatalf("expected out-of-scope finding routed to backlog, got active=%v backlog=%v", val.ActiveFindings, val.BacklogNotes)
	}

	// 2. Reject unknown field (such as injected "patch")
	withPatch := strings.Replace(validRaw, `"summary"`, `"patch":"evil","summary"`, 1)
	if _, err := ValidateReviewJSON(withPatch, baseIn); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected unknown field 'patch' rejected, got %v", err)
	}

	// 3. Reject stale revision_id
	stale := strings.Replace(validRaw, `"sha256:rev1"`, `"sha256:oldrev"`, 1)
	if _, err := ValidateReviewJSON(stale, baseIn); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected stale revision rejected, got %v", err)
	}

	// 4. Reject approve when mandatory criterion is missing
	missingCrit := `{
		"schema_version": 1,
		"task_id": "tsk_1",
		"spec_hash": "spec_abc",
		"revision_id": "sha256:rev1",
		"decision": "approve",
		"criteria": [{"id": "REQ-01", "status": "passed", "evidence": "ok"}],
		"findings": [],
		"summary": "Missing AC-01"
	}`
	if _, err := ValidateReviewJSON(missingCrit, baseIn); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected missing mandatory criterion rejected, got %v", err)
	}

	// 5. Reject approve when deterministic check failed
	detFailed := baseIn
	detFailed.DeterministicPassed = false
	if _, err := ValidateReviewJSON(validRaw, detFailed); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected approve blocked when deterministic checks failed, got %v", err)
	}

	// 6. Reject finding path traversal / .git internals
	traversal := `{
		"schema_version": 1,
		"task_id": "tsk_1",
		"spec_hash": "spec_abc",
		"revision_id": "sha256:rev1",
		"decision": "request_changes",
		"criteria": [
			{"id": "REQ-01", "status": "failed", "evidence": "bad"},
			{"id": "AC-01", "status": "passed", "evidence": "ok"}
		],
		"findings": [
			{"id": "F-01", "severity": "major", "path": "../etc/passwd", "reason": "bad path"}
		],
		"summary": "Bad"
	}`
	if _, err := ValidateReviewJSON(traversal, baseIn); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected path traversal finding rejected, got %v", err)
	}

	// 7. Reject request_changes with zero blocking findings and all criteria passed
	emptyReject := `{
		"schema_version": 1,
		"task_id": "tsk_1",
		"spec_hash": "spec_abc",
		"revision_id": "sha256:rev1",
		"decision": "request_changes",
		"criteria": [
			{"id": "REQ-01", "status": "passed", "evidence": "ok"},
			{"id": "AC-01", "status": "passed", "evidence": "ok"}
		],
		"findings": [],
		"summary": "Empty rejection"
	}`
	if _, err := ValidateReviewJSON(emptyReject, baseIn); !errors.Is(err, ErrInvalidReview) {
		t.Fatalf("expected empty request_changes rejected, got %v", err)
	}
}

func TestCriticEvaluateRetryAndPersistence(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	_, err = store.DB().ExecContext(ctx, `INSERT INTO tasks(id, title, description, spec_hash, status, priority, created_at, updated_at) VALUES ('tsk_rev', 'Title', 'Desc', 'spec_1', 'verifying', 100, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}

	revStore := NewStore(store)
	critic := NewCritic(nil, revStore, security.NewRedactor())

	// First response invalid JSON -> Critic retries once with validation feedback -> second succeeds
	mockProv := &mockCriticLLM{
		responses: []string{
			"not valid json at all",
			`{"schema_version":1,"task_id":"tsk_rev","spec_hash":"spec_1","revision_id":"sha256:r1","decision":"request_changes","criteria":[{"id":"REQ-01","status":"failed","evidence":"missing handler check"}],"findings":[{"id":"F-01","severity":"major","path":"src/a.go","line":10,"reason":"missing nil check","criterion_id":"REQ-01"}],"summary":"Fix nil check"}`,
		},
	}
	critic.SetProvider(mockProv)

	res, err := critic.EvaluateAndSave(ctx, ReviewInput{
		Task: tasks.Task{
			ID:           "tsk_rev",
			Title:        "Title",
			Description:  "Desc",
			SpecHash:     "spec_1",
			Requirements: []string{"REQ-01: Must check nil"},
		},
		ExecutionID: "exec_1",
		Snapshot: git.RevisionSnapshot{
			RevisionID:   "sha256:r1",
			PatchSHA256:  "sha256:p1",
			ChangedPaths: []string{"src/a.go"},
			Patch:        "diff --git a/src/a.go b/src/a.go\n",
		},
		DeterministicPassed: true,
	})
	if err != nil {
		t.Fatalf("expected Critic repair retry to succeed, got %v", err)
	}
	if res.LLMCalls != 2 || res.Review.Decision != DecisionRequestChanges {
		t.Fatalf("unexpected critic metrics/result: %+v", res)
	}
	stored, err := revStore.LatestForRevision(ctx, "tsk_rev", "sha256:r1")
	if err != nil || stored.ID == "" || len(stored.Findings) != 1 {
		t.Fatalf("expected stored review in SQLite, got %+v err=%v", stored, err)
	}
}
