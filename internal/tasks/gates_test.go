package tasks

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestAcceptanceGateRequiresCurrentCriterionEvidence(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "gates.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService(store, approvals.NewService(store))
	ctx := context.Background()
	task, err := svc.CreateDraft(ctx, DraftInput{Title: "gate test", Description: "implement", AcceptanceCriteria: []string{"first criterion", "second criterion"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []domain.TaskStatus{domain.TaskAwaitingApproval, domain.TaskApproved, domain.TaskQueued, domain.TaskRunning, domain.TaskVerifying} {
		if _, err := svc.Transition(ctx, task.ID, status, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Transition(ctx, task.ID, domain.TaskCompleted, "agent says done"); err == nil {
		t.Fatal("completion without criterion evidence should be blocked")
	}
	svc.SetRevisionInfo(ctx, task.ID, "revision-1", "revision-1")
	gate, err := svc.AcceptanceReadiness(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "incomplete" || len(gate.Missing) != 2 {
		t.Fatalf("unexpected incomplete gate: %+v", gate)
	}
	for i := range task.AcceptanceCriteria {
		id := ExtractSpecItemID(NormalizeSpecItems([]string{task.AcceptanceCriteria[i]}, "AC")[0])
		_, err := svc.RecordGateEvidence(ctx, GateEvidence{TaskID: task.ID, CriterionID: id, Gate: "acceptance", Status: "passed", Source: "test_artifact", ArtifactRef: "tests/result.json sha256:abc", RevisionID: "revision-1"})
		if err != nil {
			t.Fatal(err)
		}
	}
	gate, err = svc.AcceptanceReadiness(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "accepted" {
		t.Fatalf("expected accepted gate with per-criterion evidence, got %+v", gate)
	}
	if _, err := svc.Transition(ctx, task.ID, domain.TaskCompleted, "verified"); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceEvidenceCannotBeAgentAssertionOrStaleRevision(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "evidence.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService(store, approvals.NewService(store))
	ctx := context.Background()
	task, err := svc.CreateDraft(ctx, DraftInput{Title: "gate evidence", Description: "test", AcceptanceCriteria: []string{"criterion"}})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetRevisionInfo(ctx, task.ID, "revision-new", "")
	id := ExtractSpecItemID(task.AcceptanceCriteria[0])
	if _, err := svc.RecordGateEvidence(ctx, GateEvidence{TaskID: task.ID, CriterionID: id, Gate: "acceptance", Status: "passed", Source: "agent_report", ArtifactRef: "done"}); err == nil {
		t.Fatal("agent prose must not count as evidence")
	}
	if _, err := svc.RecordGateEvidence(ctx, GateEvidence{TaskID: task.ID, CriterionID: id, Gate: "acceptance", Status: "passed", Source: "test_artifact", ArtifactRef: "result.json", RevisionID: "revision-old"}); err == nil {
		t.Fatal("stale evidence must be rejected")
	}
}

func TestVerificationGateNeedsPersistedChecks(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "verification.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService(store, approvals.NewService(store))
	task, err := svc.CreateDraft(context.Background(), DraftInput{Title: "verify", Description: "test"})
	if err != nil {
		t.Fatal(err)
	}
	gate, err := svc.VerificationGate(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "insufficient_evidence" {
		t.Fatalf("expected missing evidence, got %+v", gate)
	}
}

func TestVerificationGateRejectsChecksFromStaleRevision(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "stale-verification.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := NewService(store, approvals.NewService(store))
	ctx := context.Background()
	task, err := svc.CreateDraft(ctx, DraftInput{Title: "revision verification", Description: "change"})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetRevisionInfo(ctx, task.ID, "revision-current", "revision-current")
	if err := svc.SaveExecution(ctx, Execution{
		ID: "execution-old", TaskID: task.ID, Status: "completed", RevisionID: "revision-old",
		Checks: []Check{{Name: "tests", Ran: true, Passed: true}}, StartedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	gate, err := svc.VerificationGate(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gate.Status != "insufficient_evidence" || len(gate.Missing) == 0 {
		t.Fatalf("stale checks must not verify current revision: %+v", gate)
	}
}
