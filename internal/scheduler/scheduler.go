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
	return &Scheduler{store: store, runner: runner}
}

// SetErrorRedactor sanitizes runner failures before persisting them in SQLite.
// Configure it before Start; the callback is immutable while jobs are running.
func (s *Scheduler) SetErrorRedactor(redact func(string) string) {
	s.redactError = redact
}

// ParseNextRun computes the next UTC execution time for supported expressions:
// "@every <duration>" (e.g. "@every 1h", "@every 15m"), "@hourly", "@daily", or "HH:MM" (daily UTC).
func ParseNextRun(expr string, from time.Time) (time.Time, error) {
	e := strings.TrimSpace(strings.ToLower(expr))
	switch {
	case e == "@hourly":
		return from.UTC().Add(time.Hour), nil
	case e == "@daily":
		return from.UTC().Add(24 * time.Hour), nil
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
		next := time.Date(from.UTC().Year(), from.UTC().Month(), from.UTC().Day(), h, m, 0, 0, time.UTC)
		if !next.After(from.UTC()) {
			next = next.Add(24 * time.Hour)
		}
		return next, nil
	default:
		return time.Time{}, fmt.Errorf("unsupported schedule_expr %q (use @every <dur>, @hourly, @daily, or HH:MM)", expr)
	}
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
	nextRun, err := ParseNextRun(expr, now)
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
	nextRun, err := ParseNextRun(expr, time.Now().UTC())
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
		Description: "Create a recurring scheduled job (@every 1h, @hourly, @daily, or HH:MM UTC).",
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
