package scheduler

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestScheduler_CreateRunDueAndIsolation(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	var ranCount atomic.Int32
	sched := New(store, func(ctx context.Context, job Job) error {
		if domain.UserIDFromContext(ctx) != "u1" {
			t.Fatalf("expected job owner u1, got %q", domain.UserIDFromContext(ctx))
		}
		ranCount.Add(1)
		return nil
	})

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Username: "u1", Role: domain.RoleUser})
	ctxU2 := domain.WithUser(context.Background(), &domain.User{ID: "u2", Username: "u2", Role: domain.RoleUser})

	job, err := sched.Create(ctxU1, "", "hourly-check", "@every 1h", "check health", "conversation")
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	// Cross-user isolation: u2 cannot list, toggle, or delete u1's job.
	u2Jobs, err := sched.List(ctxU2)
	if err != nil || len(u2Jobs) != 0 {
		t.Fatalf("expected 0 jobs for u2, got %d (err=%v)", len(u2Jobs), err)
	}
	if err := sched.SetEnabled(ctxU2, job.ID, false); err == nil {
		t.Fatal("expected u2 SetEnabled to fail")
	}
	if err := sched.Delete(ctxU2, job.ID); err == nil {
		t.Fatal("expected u2 Delete to fail")
	}

	// Simulate time advancing past next_run_at.
	ran, err := sched.RunDue(context.Background(), time.Now().UTC().Add(2*time.Hour))
	if err != nil || ran != 1 || ranCount.Load() != 1 {
		t.Fatalf("expected 1 due job run, got ran=%d count=%d err=%v", ran, ranCount.Load(), err)
	}
}
