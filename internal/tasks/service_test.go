package tasks

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestTaskFSMClaimUniquenessApprovalBindingAndRecovery(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	aprSvc := approvals.NewService(store)
	taskSvc := NewService(store, aprSvc)
	ctx := context.Background()

	// Create draft -> cannot skip directly to completed or running
	tsk, err := taskSvc.CreateDraft(ctx, DraftInput{
		Title:       "Fix auth bug",
		Description: "Fix token expiration check",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := taskSvc.Transition(ctx, tsk.ID, domain.TaskCompleted, ""); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected invalid transition draft->completed, got %v", err)
	}

	// Request approval -> approve -> queue
	tsk, err = taskSvc.RequestApproval(ctx, tsk.ID)
	if err != nil || tsk.Status != domain.TaskAwaitingApproval {
		t.Fatalf("expected awaiting_approval, got %+v err=%v", tsk, err)
	}

	// Modifying spec revokes approval and resets to draft
	tsk, err = taskSvc.UpdateDraft(ctx, tsk.ID, DraftInput{Description: "Updated spec with extra scope"})
	if err != nil || tsk.Status != domain.TaskDraft {
		t.Fatalf("expected draft after spec edit, got %+v err=%v", tsk, err)
	}

	// Approve and enqueue
	tsk, err = taskSvc.ApproveAndEnqueue(ctx, tsk.ID, "admin", "approved", false)
	if err != nil || tsk.Status != domain.TaskQueued {
		t.Fatalf("expected queued after approval, got %+v err=%v", tsk, err)
	}

	// Verify approval matches exact spec hash
	if _, err := aprSvc.Verify(ctx, tsk.ID, tsk.SpecHash, domain.AccessExecute); err != nil {
		t.Fatalf("expected approval verification to succeed: %v", err)
	}
	if _, err := aprSvc.Verify(ctx, tsk.ID, "tampered-hash", domain.AccessExecute); !errors.Is(err, approvals.ErrApprovalSpecChanged) {
		t.Fatalf("expected ErrApprovalSpecChanged on mismatched hash, got %v", err)
	}

	// Concurrent workers attempting ClaimNextQueued must claim at most once
	var wg sync.WaitGroup
	var claimedCount int
	var mu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, _ := taskSvc.ClaimNextQueued(ctx)
			if ok {
				mu.Lock()
				claimedCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if claimedCount != 1 {
		t.Fatalf("expected exactly 1 worker to claim task, got %d", claimedCount)
	}

	// Simulate crash recovery -> running task becomes interrupted
	n, err := taskSvc.RecoverInterrupted(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 task recovered to interrupted, got n=%d err=%v", n, err)
	}
	reloaded, _ := taskSvc.Get(ctx, tsk.ID)
	if reloaded.Status != domain.TaskInterrupted {
		t.Fatalf("expected interrupted status after recovery, got %s", reloaded.Status)
	}
}

func TestSpecIDNormalizationAndExtendedSpecFields(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	aprSvc := approvals.NewService(store)
	taskSvc := NewService(store, aprSvc)
	ctx := context.Background()

	tsk, err := taskSvc.CreateDraft(ctx, DraftInput{
		Title:              "Structured spec test",
		Description:        "Verify REQ/AC IDs and forbidden actions",
		Requirements:       []string{"Validate tokens", "REQ-05: Custom existing ID"},
		AcceptanceCriteria: []string{"Unit tests pass"},
		ForbiddenActions:   []string{"Do not disable auth checks"},
		LinkedDecisions:    []string{"ADR-007"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tsk.Requirements) != 2 || tsk.Requirements[0] != "REQ-01: Validate tokens" || tsk.Requirements[1] != "REQ-05: Custom existing ID" {
		t.Fatalf("unexpected normalized requirements: %v", tsk.Requirements)
	}
	if len(tsk.AcceptanceCriteria) != 1 || tsk.AcceptanceCriteria[0] != "AC-01: Unit tests pass" {
		t.Fatalf("unexpected normalized acceptance criteria: %v", tsk.AcceptanceCriteria)
	}
	if ExtractSpecItemID(tsk.Requirements[0]) != "REQ-01" || ExtractSpecItemID(tsk.AcceptanceCriteria[0]) != "AC-01" {
		t.Fatalf("ExtractSpecItemID failed")
	}

	got, err := taskSvc.Get(ctx, tsk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ForbiddenActions) != 1 || got.ForbiddenActions[0] != "Do not disable auth checks" {
		t.Fatalf("expected forbidden actions persisted, got %v", got.ForbiddenActions)
	}
	if len(got.LinkedDecisions) != 1 || got.LinkedDecisions[0] != "ADR-007" {
		t.Fatalf("expected linked decisions persisted, got %v", got.LinkedDecisions)
	}
	if got.MaxCorrections != 3 {
		t.Fatalf("expected default max_corrections=3, got %d", got.MaxCorrections)
	}

	oldHash := got.SpecHash
	updated, err := taskSvc.UpdateDraft(ctx, tsk.ID, DraftInput{
		ForbiddenActions: []string{"Do not disable auth checks", "Do not alter migrations"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.SpecHash == oldHash {
		t.Fatalf("expected SpecHash to change when ForbiddenActions changed")
	}
}
