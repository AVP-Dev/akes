package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func TestParseNextRunInHHMMUsesZone(t *testing.T) {
	msk := mustLocation(t, "Europe/Moscow")
	// 2026-12-13 10:00 UTC = 13:00 MSK. Next 09:30 MSK is tomorrow 06:30 UTC.
	from := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	next, err := ParseNextRunIn("09:30", from, msk)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 14, 6, 30, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v want %v", next, want)
	}
	// Same-day future slot: 15:00 MSK == 12:00 UTC from 10:00 UTC.
	next, err = ParseNextRunIn("15:00", from, msk)
	if err != nil {
		t.Fatal(err)
	}
	want = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("same-day: got %v want %v", next, want)
	}
}

func TestParseNextRunInDailyIsLocalMidnight(t *testing.T) {
	msk := mustLocation(t, "Europe/Moscow")
	// 2026-12-13 10:00 UTC = 13:00 MSK -> next MSK midnight is 21:00 UTC same day.
	from := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	next, err := ParseNextRunIn("@daily", from, msk)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v want %v", next, want)
	}
	if got := next.In(msk); got.Hour() != 0 || got.Minute() != 0 {
		t.Fatalf("expected local midnight, got %v", got)
	}
}

func TestParseNextRunInHourlyAlignsToBoundary(t *testing.T) {
	msk := mustLocation(t, "Europe/Moscow")
	from := time.Date(2026, 12, 13, 10, 24, 0, 0, time.UTC) // 13:24 MSK
	next, err := ParseNextRunIn("@hourly", from, msk)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC) // 14:00 MSK
	if !next.Equal(want) {
		t.Fatalf("got %v want %v", next, want)
	}
}

func TestParseNextRunInEveryIgnoresZone(t *testing.T) {
	msk := mustLocation(t, "Europe/Moscow")
	from := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	next, err := ParseNextRunIn("@every 1h", from, msk)
	if err != nil {
		t.Fatal(err)
	}
	if want := from.Add(time.Hour); !next.Equal(want) {
		t.Fatalf("got %v want %v", next, want)
	}
}

func TestParseNextRunInDSTSpringGap(t *testing.T) {
	ny := mustLocation(t, "America/New_York")
	// 2026-03-08: clocks jump 02:00 -> 03:00 EDT. 02:30 does not exist; the
	// slot must resolve to the first valid instant after the gap (03:00 EDT
	// == 07:00 UTC).
	from := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC) // 00:00 EST
	next, err := ParseNextRunIn("02:30", from, ny)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v (%v) want %v", next, next.In(ny), want)
	}
	if got := next.In(ny); got.Hour() != 3 || got.Minute() != 0 {
		t.Fatalf("expected 03:00 EDT after gap, got %v", got)
	}
}

func TestParseNextRunInDSTFallFoldFirstOccurrence(t *testing.T) {
	ny := mustLocation(t, "America/New_York")
	// 2026-11-01: 02:00 EDT falls back to 01:00 EST, so 01:30 occurs twice:
	// first at 05:30 UTC (EDT, UTC-4), then at 06:30 UTC (EST, UTC-5).
	// ADR-039 pins the first occurrence.
	from := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC) // 00:00 EDT
	next, err := ParseNextRunIn("01:30", from, ny)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v want first occurrence %v", next, want)
	}
}

func TestParseNextRunUTCBackwardCompatible(t *testing.T) {
	from := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	next, err := ParseNextRun("09:30", from)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC); !next.Equal(want) {
		t.Fatalf("got %v want %v", next, want)
	}
}

func TestIsWallClockExpr(t *testing.T) {
	for expr, want := range map[string]bool{
		"09:30":        true,
		" @daily ":     true,
		"@every 1h":    false,
		"@hourly":      false,
		"@every 09:30": false,
	} {
		if got := IsWallClockExpr(expr); got != want {
			t.Fatalf("IsWallClockExpr(%q)=%v want %v", expr, got, want)
		}
	}
}

func TestRecalculateNextRunsMovesFutureWallClockOnly(t *testing.T) {
	msk := mustLocation(t, "Europe/Moscow")
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sched := New(store, nil)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "owner", Role: domain.RoleUser})

	future, err := sched.Create(ctx, "", "future-0930", "09:30", "p", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	due, err := sched.Create(ctx, "", "due-0930", "09:30", "p", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := sched.Create(ctx, "", "rel", "@every 1h", "p", "conversation")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// future job: next run tomorrow 06:30 UTC (09:30 MSK) — must be recomputed
	// in the new zone only via the wall-clock path; set it explicitly to a
	// far-future UTC instant first.
	futureNext := now.Add(30 * 24 * time.Hour).Truncate(time.Second)
	if _, err := store.DB().ExecContext(ctx, `UPDATE scheduled_jobs SET next_run_at=? WHERE id=?`,
		futureNext.Format(time.RFC3339), future.ID); err != nil {
		t.Fatal(err)
	}
	// due job: already past -> must remain untouched (runs once as stored).
	dueNext := now.Add(-time.Hour).Format(time.RFC3339)
	if _, err := store.DB().ExecContext(ctx, `UPDATE scheduled_jobs SET next_run_at=? WHERE id=?`, dueNext, due.ID); err != nil {
		t.Fatal(err)
	}
	relNext := now.Add(2 * time.Hour).Truncate(time.Second).Format(time.RFC3339)
	if _, err := store.DB().ExecContext(ctx, `UPDATE scheduled_jobs SET next_run_at=? WHERE id=?`, relNext, rel.ID); err != nil {
		t.Fatal(err)
	}

	updated, err := sched.RecalculateNextRuns(ctx, msk)
	if err != nil {
		t.Fatal(err)
	}
	if updated != 1 {
		t.Fatalf("expected exactly 1 recomputed job, got %d", updated)
	}

	jobs, err := sched.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Job{}
	for _, j := range jobs {
		byID[j.ID] = j
	}
	if byID[due.ID].NextRunAt != dueNext {
		t.Fatalf("due job must be untouched: got %s want %s", byID[due.ID].NextRunAt, dueNext)
	}
	if byID[rel.ID].NextRunAt != relNext {
		t.Fatalf("@every job must be untouched: got %s want %s", byID[rel.ID].NextRunAt, relNext)
	}
	recomputed, err := time.Parse(time.RFC3339, byID[future.ID].NextRunAt)
	if err != nil {
		t.Fatal(err)
	}
	if recomputed.Equal(futureNext) {
		t.Fatal("future wall-clock job was not recomputed")
	}
	local := recomputed.In(msk)
	if local.Hour() != 9 || local.Minute() != 30 {
		t.Fatalf("recomputed slot must be 09:30 MSK, got %v", local)
	}
	if !recomputed.After(now) {
		t.Fatalf("recomputed slot must be in the future, got %v (now %v)", recomputed, now)
	}
}
