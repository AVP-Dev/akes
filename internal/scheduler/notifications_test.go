package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func TestDurableAutomationRecoveryAndNotificationRetry(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	userStore := users.NewStore(store)
	owner, err := userStore.CreateUser(ctx, "owner", domain.RoleUser, "hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	other, err := userStore.CreateUser(ctx, "other", domain.RoleUser, "hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx, otherCtx := domain.WithUser(ctx, owner), domain.WithUser(ctx, other)
	first := New(store, nil)
	code, err := first.NewTelegramCode(ownerCtx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := first.PairTelegram(ctx, 10, code, other.ID); err != nil || ok {
		t.Fatalf("must respect existing allowlist ownership: %v %v", ok, err)
	}
	if ok, err := first.PairTelegram(ctx, 10, code, ""); err != nil || !ok {
		t.Fatalf("pairing failed: %v %v", ok, err)
	}
	if ok, err := first.PairTelegram(ctx, 11, code, ""); err != nil || ok {
		t.Fatalf("pairing code can be used only once: %v %v", ok, err)
	}
	job, err := first.Create(ownerCtx, "", "Daily summary", "@every 1m", "Check status", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetNotificationMode(otherCtx, job.ID, "summary"); err == nil {
		t.Fatal("foreign user changed notification mode")
	}
	if err := first.SetNotificationMode(ownerCtx, job.ID, "summary"); err != nil {
		t.Fatal(err)
	}
	interrupted, err := first.Create(ownerCtx, "", "Interrupted", "@every 1m", "Already started", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().UTC().Add(2 * time.Minute)
	if err := first.enqueueDue(ctx, due); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE scheduled_job_runs SET state='running' WHERE job_id=?`, interrupted.ID); err != nil {
		t.Fatal(err)
	}
	if status, err := first.QueueStatus(ctx); err != nil || status.Queued != 1 || status.Running != 1 {
		t.Fatalf("expected the durable queued and running counts, got %+v (%v)", status, err)
	}

	runs := 0
	second := New(store, func(_ context.Context, job Job) (Result, error) {
		runs++
		return Result{ID: "conv_result", Kind: "conversation", Summary: "Change detected. token=sensitive"}, nil
	})
	second.SetErrorRedactor(func(text string) string { return strings.ReplaceAll(text, "sensitive", "[REDACTED]") })
	sends := 0
	second.ConfigureNotifications(func(_ context.Context, chat int64, body string) error {
		sends++
		if chat != 10 || !strings.Contains(body, "Change detected") || strings.Contains(body, "sensitive") ||
			!strings.Contains(body, "https://akes.example/?conv=conv_result") {
			return errors.New("wrong notification payload")
		}
		if sends == 1 {
			return errors.New("temporary Telegram failure")
		}
		return nil
	}, "https://akes.example")
	if err := second.recoverRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := second.RunDue(ctx, due); err != nil || n != 1 || runs != 1 {
		t.Fatalf("expected just the queued run after restart: n=%d ran=%d err=%v", n, runs, err)
	}
	if status, err := second.QueueStatus(ctx); err != nil || status.Queued != 0 || status.Running != 0 || status.PendingDelivery != 1 {
		t.Fatalf("expected just a pending delivery, got %+v (%v)", status, err)
	}
	if err := second.deliverDue(ctx, due); err != nil || sends != 1 {
		t.Fatalf("expected first delivery attempt: sends=%d err=%v", sends, err)
	}
	if err := second.deliverDue(ctx, due.Add(2*time.Minute)); err != nil || sends != 2 || runs != 1 {
		t.Fatalf("expected an independent delivery retry: sends=%d runs=%d err=%v", sends, runs, err)
	}
	history, err := second.RecentRuns(ownerCtx)
	if err != nil || len(history) != 2 {
		t.Fatalf("expected persisted history for both runs: %+v %v", history, err)
	}
	for _, run := range history {
		switch run.JobID {
		case job.ID:
			if run.State != "ok" || run.Delivery != "sent" || run.ResultID != "conv_result" {
				t.Fatalf("unexpected completed run: %+v", run)
			}
		case interrupted.ID:
			if run.State != "interrupted" {
				t.Fatalf("started run should not be replayed: %+v", run)
			}
		}
	}
	if foreign, err := second.RecentRuns(otherCtx); err != nil || len(foreign) != 0 {
		t.Fatalf("foreign history leaked: %+v %v", foreign, err)
	}
	if err := second.DisconnectTelegram(ownerCtx); err != nil || second.TelegramLinked(ownerCtx) {
		t.Fatalf("expected detached chat: %v", err)
	}
}
