package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
	"github.com/AVP-Dev/akes/internal/tools"
)

// Job represents a persisted scheduled job in SQLite.
type Job struct {
	ID               string `json:"id"`
	UserID           string `json:"user_id"`
	ProjectID        string `json:"project_id"`
	Name             string `json:"name"`
	ScheduleExpr     string `json:"schedule_expr"`
	Prompt           string `json:"prompt"`
	Kind             string `json:"kind"` // "conversation" or "task_draft"
	Enabled          bool   `json:"enabled"`
	NextRunAt        string `json:"next_run_at"`
	LastRunAt        string `json:"last_run_at"`
	LastStatus       string `json:"last_status"`
	LastError        string `json:"last_error"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
	NotificationMode string `json:"notification_mode"`
}

// JobRunner executes a due job under the owner's user context.
type JobRunner func(ctx context.Context, job Job) (Result, error)

// Scheduler manages SQLite-backed recurring jobs.
type Scheduler struct {
	store               *storage.Store
	runner              JobRunner
	redactError         func(string) string
	resolver            akestimezone.Resolver
	send                func(context.Context, int64, string) error
	notificationBaseURL *url.URL
	reportError         func(context.Context, error)
	runMu               sync.Mutex
	lastPoll            atomic.Int64

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New creates a Scheduler backed by SQLite.
func New(store *storage.Store, runner JobRunner) *Scheduler {
	return &Scheduler{store: store, runner: runner, resolver: akestimezone.UTCResolver()}
}

// SetTimezoneResolver sets the effective-zone resolver used for wall-clock
// schedule interpretation (ADR-039). Configure it before Start.
func (s *Scheduler) SetTimezoneResolver(resolver akestimezone.Resolver) {
	if resolver != nil {
		s.resolver = resolver
	}
}

func (s *Scheduler) locationFor(ctx context.Context, userID string) *time.Location {
	if s.resolver == nil {
		return time.UTC
	}
	res := s.resolver.LocationForUser(ctx, userID)
	if res.Err != nil {
		s.report(ctx, res.Err)
	}
	if res.Location == nil {
		return time.UTC
	}
	return res.Location
}

// SetErrorRedactor sanitizes runner failures before persisting them in SQLite.
// Configure it before Start; the callback is immutable while jobs are running.
func (s *Scheduler) SetErrorRedactor(redact func(string) string) {
	s.redactError = redact
}

// ParseNextRun computes the next UTC execution time for supported expressions
// interpreted in UTC. Prefer ParseNextRunIn with the effective timezone.
func ParseNextRun(expr string, from time.Time) (time.Time, error) {
	return ParseNextRunIn(expr, from, time.UTC)
}

// maxDSTSearchDays bounds the day-scan for a valid wall-clock instant so exotic
// zones/shifts cannot loop forever (ADR-039).
const maxDSTSearchDays = 5

// ParseNextRunIn computes the next execution instant (returned in UTC) for
// supported expressions interpreted in loc:
//
//   - "@every <duration>": relative, zone-independent.
//   - "@hourly": next hour boundary in loc.
//   - "@daily": next local midnight in loc (00:00).
//   - "HH:MM": daily wall-clock time in loc.
//
// DST policy (ADR-039): a nonexistent wall time (spring gap) resolves to the
// first valid instant after the gap; an ambiguous wall time (fall fold)
// resolves to its first occurrence. All calendar arithmetic happens in loc;
// the result is converted to UTC only at the end.
func ParseNextRunIn(expr string, from time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	e := strings.TrimSpace(strings.ToLower(expr))
	switch {
	case e == "@hourly":
		local := from.In(loc)
		next := local.Truncate(time.Hour).Add(time.Hour)
		return next.UTC(), nil
	case e == "@daily":
		return nextWallClockIn(from, loc, 0, 0)
	case strings.HasPrefix(e, "@every "):
		d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(e, "@every ")))
		if err != nil || d < time.Minute {
			return time.Time{}, errors.New("@every duration must be >= 1m")
		}
		return from.UTC().Add(d), nil
	case strings.Contains(e, ":"):
		parts := strings.Split(e, ":")
		if len(parts) != 2 {
			return time.Time{}, fmt.Errorf("invalid HH:MM schedule %q", expr)
		}
		h, err1 := strconv.Atoi(parts[0])
		m, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			return time.Time{}, fmt.Errorf("invalid HH:MM schedule %q", expr)
		}
		return nextWallClockIn(from, loc, h, m)
	default:
		return time.Time{}, fmt.Errorf("unsupported schedule_expr %q (use @every <dur>, @hourly, @daily, or HH:MM)", expr)
	}
}

// IsWallClockExpr reports whether expr is interpreted as wall-clock in a zone
// (HH:MM or @daily) and therefore depends on the effective timezone.
func IsWallClockExpr(expr string) bool {
	e := strings.TrimSpace(strings.ToLower(expr))
	return e == "@daily" || (strings.Contains(e, ":") && !strings.HasPrefix(e, "@"))
}

// nextWallClockIn finds the first instant strictly after from whose wall-clock
// time in loc is h:m (with DST gap/fold resolution), scanning whole days in
// loc with a bounded search.
func nextWallClockIn(from time.Time, loc *time.Location, h, m int) (time.Time, error) {
	fromUTC := from.UTC()
	y, mo, d := from.In(loc).Date()
	base := time.Date(y, mo, d, 0, 0, 0, 0, loc)
	for day := 0; day < maxDSTSearchDays; day++ {
		dayStart := base.AddDate(0, 0, day)
		candidate, ok := wallClockOnDay(dayStart, loc, h, m)
		if !ok {
			continue
		}
		if candidate.After(fromUTC) {
			return candidate, nil
		}
	}
	return time.Time{}, fmt.Errorf("no valid %02d:%02d occurrence within %d days in %s", h, m, maxDSTSearchDays, loc)
}

// wallClockOnDay resolves wall time h:m on the calendar day of dayStart in loc.
// For nonexistent times it returns the first valid instant after the gap; for
// ambiguous times the first occurrence. ok=false only if the whole day is
// skipped (e.g. a skipped date).
func wallClockOnDay(dayStart time.Time, loc *time.Location, h, m int) (time.Time, bool) {
	y, mo, d := dayStart.Date()
	// Start from the day's first valid instant (midnight may itself be gapped).
	dayBegin := firstValidOnOrAfter(time.Date(y, mo, d, 0, 0, 0, 0, loc), loc)
	target := time.Date(y, mo, d, h, m, 0, 0, loc)
	if isAmbiguousWallClock(target, loc) {
		// Fall fold: time.Date picks one of the occurrences (Go picks the
		// later one for ambiguous times); step back by the offset delta to
		// reach the first occurrence when it still falls on this wall time.
		_, offBefore := target.Add(-2 * time.Hour).In(loc).Zone()
		_, offAt := target.In(loc).Zone()
		if offBefore > offAt {
			first := target.Add(-time.Duration(offBefore-offAt) * time.Second)
			if fy, fm, fd := first.In(loc).Date(); fy == y && fm == mo && fd == d && first.In(loc).Hour() == h && first.In(loc).Minute() == m {
				return first.UTC(), true
			}
		}
	}
	if wallClockMatches(target, loc, y, mo, d, h, m) {
		return target.UTC(), true
	}
	// Nonexistent (spring gap): time.Date normalizes e.g. 02:30 to 03:30 EDT,
	// but ADR-039 pins the first valid instant after the gap (03:00 EDT).
	// Find the transition boundary: the first minute-aligned instant whose
	// local wall clock is >= h:m on this date and whose predecessor (one
	// minute earlier) was still before the gap.
	return firstValidAfterGap(dayBegin, loc, y, mo, d, h, m)
}

// firstValidAfterGap scans the day minute by minute for the first valid
// instant at or after wall time h:m. In a spring gap the requested wall time
// never occurs, so the first instant whose local clock passes h:m — the
// transition boundary itself, e.g. 03:00 EDT — is the answer (ADR-039).
// The scan is bounded to one day (the caller already bounds days).
func firstValidAfterGap(dayBegin time.Time, loc *time.Location, y int, mo time.Month, d, h, m int) (time.Time, bool) {
	probe := dayBegin
	for i := 0; i < 24*60+120; i++ {
		lt := probe.In(loc)
		yy, mm, dd := lt.Date()
		if yy != y || mm != mo || dd != d {
			// Day rolled over without reaching h:m (skipped date): no slot today.
			if lt.After(dayBegin.AddDate(0, 0, 1)) || (yy == y && dd > d) {
				return time.Time{}, false
			}
		}
		if (lt.Hour() > h) || (lt.Hour() == h && lt.Minute() >= m) {
			if yy == y && mm == mo && dd == d {
				return probe.UTC(), true
			}
			return time.Time{}, false
		}
		probe = probe.Add(time.Minute)
	}
	return time.Time{}, false
}

func wallClockMatches(t time.Time, loc *time.Location, y int, mo time.Month, d, h, m int) bool {
	lt := t.In(loc)
	yy, mm, dd := lt.Date()
	return yy == y && mm == mo && dd == d && lt.Hour() == h && lt.Minute() == m
}

func isAmbiguousWallClock(t time.Time, loc *time.Location) bool {
	_, offA := t.In(loc).Zone()
	_, offB := t.Add(-2 * time.Hour).In(loc).Zone()
	_, offC := t.Add(2 * time.Hour).In(loc).Zone()
	return offA != offB || offA != offC
}

// firstValidOnOrAfter returns t unchanged when its wall-clock fields survive a
// round trip through loc, otherwise scans forward to the first instant whose
// wall time matches the requested date at 00:00 (gap resolution).
func firstValidOnOrAfter(t time.Time, loc *time.Location) time.Time {
	y, mo, d := t.In(loc).Date()
	if t.In(loc).Hour() == 0 && t.In(loc).Minute() == 0 && t.In(loc).Second() == 0 {
		return t
	}
	probe := t
	for i := 0; i < 26*60; i++ {
		lt := probe.In(loc)
		yy, mm, dd := lt.Date()
		if yy == y && mm == mo && dd == d && lt.Hour() == 0 && lt.Minute() == 0 {
			return probe
		}
		if lt.After(time.Date(y, mo, d, 0, 0, 0, 0, loc).AddDate(0, 0, 1)) {
			return probe
		}
		probe = probe.Add(time.Minute)
	}
	return probe
}

// Create inserts a new scheduled job scoped to the authenticated user.
func (s *Scheduler) Create(ctx context.Context, projectID, name, expr, prompt, kind string) (Job, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Job{}, errors.New("authenticated user_id required")
	}
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		var owned string
		err := s.store.DB().QueryRowContext(ctx, `SELECT id FROM projects WHERE id = ? AND user_id = ?`, projectID, userID).Scan(&owned)
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, errors.New("project not found")
		}
		if err != nil {
			return Job{}, err
		}
	}
	now := time.Now().UTC()
	nextRun, err := ParseNextRunIn(expr, now, s.locationFor(ctx, userID))
	if err != nil {
		return Job{}, err
	}
	if strings.TrimSpace(name) == "" || strings.TrimSpace(prompt) == "" {
		return Job{}, errors.New("name and prompt are required")
	}
	if kind != "task_draft" {
		kind = "conversation"
	}
	job := Job{
		ID:           domain.NewID("job"),
		UserID:       userID,
		ProjectID:    strings.TrimSpace(projectID),
		Name:         strings.TrimSpace(name),
		ScheduleExpr: strings.TrimSpace(expr),
		Prompt:       strings.TrimSpace(prompt),
		Kind:         kind,
		Enabled:      true,
		NextRunAt:    nextRun.Format(time.RFC3339),
		CreatedAt:    now.Format(time.RFC3339Nano),
		UpdatedAt:    now.Format(time.RFC3339Nano),
	}
	_, err = s.store.DB().ExecContext(ctx, `
		INSERT INTO scheduled_jobs(id, user_id, project_id, name, schedule_expr, prompt, kind, enabled, next_run_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		job.ID, job.UserID, job.ProjectID, job.Name, job.ScheduleExpr, job.Prompt, job.Kind, job.NextRunAt, job.CreatedAt, job.UpdatedAt,
	)
	return job, err
}

// List returns scheduled jobs for the authenticated user.
func (s *Scheduler) List(ctx context.Context) ([]Job, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return nil, errors.New("authenticated user_id required")
	}
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT id, user_id, project_id, name, schedule_expr, prompt, kind, enabled, next_run_at, last_run_at, last_status, last_error, created_at, updated_at, notification_mode
		FROM scheduled_jobs WHERE user_id = ? ORDER BY created_at DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		var en int
		if err := rows.Scan(&j.ID, &j.UserID, &j.ProjectID, &j.Name, &j.ScheduleExpr, &j.Prompt, &j.Kind,
			&en, &j.NextRunAt, &j.LastRunAt, &j.LastStatus, &j.LastError, &j.CreatedAt, &j.UpdatedAt, &j.NotificationMode); err != nil {
			return nil, err
		}
		j.Enabled = en == 1
		out = append(out, j)
	}
	return out, rows.Err()
}

// Update changes a user-owned scheduled job while preserving its enabled state and last-run result.
func (s *Scheduler) Update(ctx context.Context, jobID, projectID, name, expr, prompt, kind string) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return errors.New("authenticated user_id required")
	}
	name = strings.TrimSpace(name)
	prompt = strings.TrimSpace(prompt)
	projectID = strings.TrimSpace(projectID)
	if name == "" || prompt == "" {
		return errors.New("name and prompt are required")
	}
	if projectID != "" {
		var owned string
		if err := s.store.DB().QueryRowContext(ctx, `SELECT id FROM projects WHERE id = ? AND user_id = ?`, projectID, userID).Scan(&owned); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("project not found")
			}
			return err
		}
	}
	nextRun, err := ParseNextRunIn(expr, time.Now().UTC(), s.locationFor(ctx, userID))
	if err != nil {
		return err
	}
	if kind != "task_draft" {
		kind = "conversation"
	}
	res, err := s.store.DB().ExecContext(ctx, `
		UPDATE scheduled_jobs SET project_id = ?, name = ?, schedule_expr = ?, prompt = ?, kind = ?, next_run_at = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		projectID, name, strings.TrimSpace(expr), prompt, kind, nextRun.Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339Nano), jobID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetEnabled enables or disables a user-owned scheduled job.
func (s *Scheduler) SetEnabled(ctx context.Context, jobID string, enabled bool) error {
	userID := domain.UserIDFromContext(ctx)
	en := 0
	if enabled {
		en = 1
	}
	res, err := s.store.DB().ExecContext(ctx,
		`UPDATE scheduled_jobs SET enabled = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		en, time.Now().UTC().Format(time.RFC3339Nano), jobID, userID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Delete removes a user-owned scheduled job.
func (s *Scheduler) Delete(ctx context.Context, jobID string) error {
	userID := domain.UserIDFromContext(ctx)
	res, err := s.store.DB().ExecContext(ctx,
		`DELETE FROM scheduled_jobs WHERE id = ? AND user_id = ?`, jobID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Start launches the scheduling and notification loops.
func (s *Scheduler) Start(parent context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := s.recoverRuns(ctx); err != nil {
			s.report(ctx, err)
			return
		}
		var workers sync.WaitGroup
		for range 4 {
			workers.Go(func() {
				poll(ctx, time.Second, func() {
					s.report(ctx, s.drainQueue(ctx))
				})
			})
		}
		poll(ctx, interval, func() {
			now := time.Now().UTC()
			if err := s.enqueueDue(ctx, now); err != nil {
				s.report(ctx, err)
				return
			}
			s.lastPoll.Store(now.Unix())
		})
		workers.Wait()
	}()
	if s.send != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			poll(ctx, 10*time.Second, func() {
				s.report(ctx, s.deliverDue(ctx, time.Now()))
			})
		}()
	}
}

func poll(ctx context.Context, interval time.Duration, run func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		run()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Stop halts the background loops and waits for exit.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.wg.Wait()
		s.lastPoll.Store(0)
		s.cancel = nil
	}
}

// RegisterTools registers schedule.list, schedule.create, schedule.toggle, and schedule.delete.
func RegisterTools(reg *tools.Registry, sched *Scheduler) error {
	if err := reg.Register(tools.Tool{
		Name:        "schedule.list",
		Description: "List scheduled autonomous jobs for the current user.",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			jobs, err := sched.List(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"jobs": jobs, "count": len(jobs)}, nil
		},
	}); err != nil {
		return err
	}
	if err := reg.Register(tools.Tool{
		Name:        "schedule.create",
		Description: "Create a recurring scheduled job (@every 1h, @hourly, @daily at local midnight, or HH:MM in the configured timezone).",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project_id":    map[string]any{"type": "string"},
				"name":          map[string]any{"type": "string"},
				"schedule_expr": map[string]any{"type": "string"},
				"prompt":        map[string]any{"type": "string"},
				"kind":          map[string]any{"type": "string", "enum": []string{"conversation", "task_draft"}},
			},
			"required": []string{"name", "schedule_expr", "prompt"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			pid, _ := args["project_id"].(string)
			name, _ := args["name"].(string)
			expr, _ := args["schedule_expr"].(string)
			prompt, _ := args["prompt"].(string)
			kind, _ := args["kind"].(string)
			return sched.Create(ctx, pid, name, expr, prompt, kind)
		},
	}); err != nil {
		return err
	}
	if err := reg.Register(tools.Tool{
		Name:        "schedule.toggle",
		Description: "Enable or disable a scheduled job.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":  map[string]any{"type": "string"},
				"enabled": map[string]any{"type": "boolean"},
			},
			"required": []string{"job_id", "enabled"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id, _ := args["job_id"].(string)
			en, _ := args["enabled"].(bool)
			if err := sched.SetEnabled(ctx, id, en); err != nil {
				return nil, err
			}
			return map[string]any{"job_id": id, "enabled": en}, nil
		},
	}); err != nil {
		return err
	}
	return reg.Register(tools.Tool{
		Name:        "schedule.delete",
		Description: "Delete a scheduled job.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string"},
			},
			"required": []string{"job_id"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			id, _ := args["job_id"].(string)
			if err := sched.Delete(ctx, id); err != nil {
				return nil, err
			}
			return map[string]any{"deleted": id}, nil
		},
	})
}

// RecalculateNextRuns recomputes next_run_at for future wall-clock jobs after
// a timezone change (ADR-039). Already-due jobs are left untouched so they run
// exactly once as currently stored; jobs with a queued/running occurrence keep
// that occurrence and their next slot is computed after it.
// Returns the number of jobs updated.
func (s *Scheduler) RecalculateNextRuns(ctx context.Context, loc *time.Location) (int, error) {
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT j.id, j.user_id, j.schedule_expr, j.next_run_at,
		       COALESCE((SELECT MAX(r.scheduled_at) FROM scheduled_job_runs r
		                 WHERE r.job_id=j.id AND r.state IN ('queued','running')), '')
		FROM scheduled_jobs j
		WHERE j.enabled=1 AND j.next_run_at>?
		ORDER BY j.next_run_at, j.id`, nowStr)
	if err != nil {
		return 0, err
	}
	type candidate struct{ id, userID, expr, nextRunAt, lastQueued string }
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.userID, &c.expr, &c.nextRunAt, &c.lastQueued); err != nil {
			rows.Close()
			return 0, err
		}
		if !IsWallClockExpr(c.expr) {
			continue
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	updated := 0
	for _, c := range candidates {
		base := now
		if c.lastQueued != "" {
			if t, err := time.Parse(time.RFC3339, c.lastQueued); err == nil && t.After(base) {
				base = t
			}
		}
		next, err := ParseNextRunIn(c.expr, base, loc)
		if err != nil {
			s.report(ctx, fmt.Errorf("recalculate schedule for job %s: %w", c.id, err))
			continue
		}
		nextStr := next.Format(time.RFC3339)
		if nextStr == c.nextRunAt {
			continue
		}
		updatedAt := now.Format(time.RFC3339Nano)
		res, err := s.store.DB().ExecContext(ctx,
			`UPDATE scheduled_jobs SET next_run_at=?, updated_at=? WHERE id=? AND next_run_at=? AND enabled=1`,
			nextStr, updatedAt, c.id, c.nextRunAt)
		if err != nil {
			return updated, err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			updated++
		}
	}
	return updated, nil
}
