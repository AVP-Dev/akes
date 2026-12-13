package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

type Result struct {
	ID      string
	Kind    string
	Summary string
}

type Run struct {
	ID, JobID, JobName, ScheduledAt, State, ResultID, ResultKind, Error, Delivery string
}

// QueueStatus is aggregate scheduler information for the authenticated admin page.
type QueueStatus struct {
	Queued, Running, PendingDelivery int
	LastPoll                         string
}

func (s *Scheduler) QueueStatus(ctx context.Context) (QueueStatus, error) {
	var status QueueStatus
	if last := s.lastPoll.Load(); last > 0 {
		status.LastPoll = time.Unix(last, 0).UTC().Format(time.RFC3339)
	}
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM scheduled_job_runs r JOIN scheduled_jobs j ON j.id=r.job_id
		        WHERE r.state='queued' AND j.enabled=1),
		       (SELECT count(*) FROM scheduled_job_runs WHERE state='running'),
		       (SELECT count(*) FROM automation_notification_outbox WHERE state='pending')`).
		Scan(&status.Queued, &status.Running, &status.PendingDelivery)
	return status, err
}

type occurrence struct {
	id  string
	at  string
	job Job
}

const queuedOccurrences = `
	SELECT r.id, r.scheduled_at, j.id, j.user_id, j.project_id, j.name, j.prompt, j.kind
	FROM scheduled_job_runs r JOIN scheduled_jobs j ON j.id=r.job_id
	WHERE r.state='queued' AND j.enabled=1 ORDER BY r.scheduled_at, r.id LIMIT ?`

func (item *occurrence) scan(row interface{ Scan(...any) error }) error {
	j := &item.job
	return row.Scan(&item.id, &item.at, &j.ID, &j.UserID, &j.ProjectID, &j.Name, &j.Prompt, &j.Kind)
}

func (s *Scheduler) drainQueue(ctx context.Context) error {
	for ctx.Err() == nil {
		var item occurrence
		err := item.scan(s.store.DB().QueryRowContext(ctx, queuedOccurrences, 1))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := s.execute(ctx, item); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Scheduler) SetErrorReporter(report func(context.Context, error)) {
	s.reportError = report
}

func (s *Scheduler) report(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil && s.reportError != nil {
		s.reportError(ctx, err)
	}
}

// RunDue records due occurrences and drains queued work, including occurrences
// committed by a previous process before it could start them.
func (s *Scheduler) RunDue(ctx context.Context, now time.Time) (int, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if err := s.enqueueDue(ctx, now.UTC()); err != nil {
		return 0, err
	}
	rows, err := s.store.DB().QueryContext(ctx, queuedOccurrences, 20)
	if err != nil {
		return 0, err
	}
	var queued []occurrence
	for rows.Next() {
		var item occurrence
		if err := item.scan(rows); err != nil {
			rows.Close()
			return 0, err
		}
		queued = append(queued, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	type outcome struct {
		started bool
		err     error
	}
	results := make(chan outcome, len(queued))
	workers := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, item := range queued {
		if ctx.Err() != nil {
			break
		}
		workers <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-workers }()
			started, err := s.execute(ctx, item)
			results <- outcome{started, err}
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for result := range results {
		if result.started {
			count++
		}
		err = errors.Join(err, result.err)
	}
	return count, err
}

func (s *Scheduler) enqueueDue(ctx context.Context, now time.Time) error {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowStr := now.Format(time.RFC3339)
	rows, err := tx.QueryContext(ctx, `
		SELECT j.id, j.user_id, j.schedule_expr, j.next_run_at FROM scheduled_jobs j
		WHERE j.enabled=1 AND j.next_run_at<=?
		AND NOT EXISTS (SELECT 1 FROM scheduled_job_runs r WHERE r.job_id=j.id AND r.state IN ('queued','running'))
		ORDER BY j.next_run_at, j.id LIMIT 20`, nowStr)
	if err != nil {
		return err
	}
	type due struct{ id, userID, expr, at string }
	var jobs []due
	for rows.Next() {
		var job due
		if err := rows.Scan(&job.id, &job.userID, &job.expr, &job.at); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, job)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		next, err := ParseNextRunIn(job.expr, now, s.locationFor(ctx, job.userID))
		if err != nil {
			next = now.Add(24 * time.Hour)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO scheduled_job_runs(id,job_id,scheduled_at,state) VALUES(?,?,?,'queued')`,
			domain.NewID("run"), job.id, job.at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE scheduled_jobs SET next_run_at=? WHERE id=?`, next.Format(time.RFC3339), job.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Scheduler) execute(ctx context.Context, item occurrence) (bool, error) {
	startedAt := time.Now().UTC().Format(time.RFC3339)
	res, err := s.store.DB().ExecContext(ctx, `
		UPDATE scheduled_job_runs SET state='running', started_at=? WHERE id=? AND state='queued'
		AND EXISTS (SELECT 1 FROM scheduled_jobs j WHERE j.id=job_id AND j.enabled=1)`, startedAt, item.id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	result, runErr := s.runJob(ctx, item.job)
	state, errorText := "ok", ""
	if runErr != nil {
		state, errorText = "error", runErr.Error()
		if ctx.Err() != nil {
			state = "interrupted"
		}
		if s.redactError != nil {
			errorText = s.redactError(errorText)
		}
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return true, s.complete(persist, item, state, errorText, result)
}

func (s *Scheduler) runJob(ctx context.Context, job Job) (result Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("job runner panic: %v", recovered)
		}
	}()
	if s.runner == nil {
		return Result{}, nil
	}
	return s.runner(domain.WithUser(ctx, &domain.User{ID: job.UserID, Role: domain.RoleUser}), job)
}

func (s *Scheduler) complete(ctx context.Context, item occurrence, state, errorText string, result Result) error {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	updated, err := tx.ExecContext(ctx, `UPDATE scheduled_job_runs SET state=?, finished_at=?, error=?, result_id=?, result_kind=?
		WHERE id=? AND state='running'`, state, now, errorText, result.ID, result.Kind, item.id)
	if err != nil {
		return err
	}
	if n, err := updated.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE scheduled_jobs SET last_run_at=?,last_status=?,last_error=? WHERE id=?`,
		item.at, state, errorText, item.job.ID); err != nil {
		return err
	}
	if err := s.enqueueNotification(ctx, tx, item, state, result, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Scheduler) recoverRuns(ctx context.Context) error {
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT r.id, r.scheduled_at, j.id, j.name FROM scheduled_job_runs r
		JOIN scheduled_jobs j ON j.id=r.job_id WHERE r.state='running'`)
	if err != nil {
		return err
	}
	var runs []occurrence
	for rows.Next() {
		var item occurrence
		if err := rows.Scan(&item.id, &item.at, &item.job.ID, &item.job.Name); err != nil {
			rows.Close()
			return err
		}
		runs = append(runs, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range runs {
		if err := s.complete(ctx, item, "interrupted", "server stopped before the result was recorded", Result{}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) RecentRuns(ctx context.Context) ([]Run, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return nil, sql.ErrNoRows
	}
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT r.id,j.id,j.name,r.scheduled_at,r.state,r.result_id,r.result_kind,r.error,COALESCE(o.state,'')
		FROM scheduled_job_runs r JOIN scheduled_jobs j ON j.id=r.job_id
		LEFT JOIN automation_notification_outbox o ON o.run_id=r.id
		WHERE j.user_id=? ORDER BY r.scheduled_at DESC,r.id DESC LIMIT 50`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.JobID, &r.JobName, &r.ScheduledAt, &r.State, &r.ResultID, &r.ResultKind, &r.Error, &r.Delivery); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
