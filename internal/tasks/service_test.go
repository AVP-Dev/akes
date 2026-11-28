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
