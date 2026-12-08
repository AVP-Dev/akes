package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestSchedulerRedactsPersistedRunErrors(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sched := New(store, func(context.Context, Job) error { return errors.New("token=sensitive-value") })
	sched.SetErrorRedactor(func(s string) string { return strings.ReplaceAll(s, "sensitive-value", "[REDACTED]") })
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "owner", Role: domain.RoleUser})
	if _, err := sched.Create(ctx, "", "failure", "@every 1m", "test", "conversation"); err != nil {
		t.Fatal(err)
	}
	if _, err := sched.RunDue(context.Background(), time.Now().UTC().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	jobs, err := sched.List(ctx)
	if err != nil || len(jobs) != 1 || strings.Contains(jobs[0].LastError, "sensitive-value") || !strings.Contains(jobs[0].LastError, "[REDACTED]") {
		t.Fatalf("expected sanitized run error, got %+v err=%v", jobs, err)
	}
}

func TestSchedulerUpdateOwnership(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sched := New(store, nil)
	owner := domain.WithUser(context.Background(), &domain.User{ID: "owner", Role: domain.RoleUser})
	other := domain.WithUser(context.Background(), &domain.User{ID: "other", Role: domain.RoleUser})
	job, err := sched.Create(owner, "", "before", "@daily", "old prompt", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	if err := sched.Update(other, job.ID, "", "stolen", "@hourly", "changed", "task_draft"); err == nil {
		t.Fatal("expected cross-user update to fail")
	}
	if err := sched.Update(owner, job.ID, "", "after", "@hourly", "new prompt", "task_draft"); err != nil {
		t.Fatal(err)
	}
	jobs, err := sched.List(owner)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "after" || jobs[0].Kind != "task_draft" || jobs[0].ScheduleExpr != "@hourly" || jobs[0].Prompt != "new prompt" {
		t.Fatalf("updated automation not persisted: %+v err=%v", jobs, err)
	}
}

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
