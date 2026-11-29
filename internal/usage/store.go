package usage

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/storage"
)

// Event records a single LLM, ASR, or Executor usage event without storing prompt/response content.
type Event struct {
	ID                string  `json:"id"`
	UserID            string  `json:"user_id"`
	ConnectionID      string  `json:"connection_id"`
	ProviderPreset    string  `json:"provider_preset"`
	ModelID           string  `json:"model_id"`
	RoleName          string  `json:"role_name"`
	ProjectID         string  `json:"project_id"`
	TaskID            string  `json:"task_id"`
	RequestCount      int     `json:"request_count"`
	InputTokens       int     `json:"input_tokens"`
	OutputTokens      int     `json:"output_tokens"`
	CachedTokens      int     `json:"cached_tokens"`
	ReasoningTokens   int     `json:"reasoning_tokens"`
	ASRSeconds        float64 `json:"asr_seconds"`
	LatencyMS         int64   `json:"latency_ms"`
	CostUSD           float64 `json:"cost_usd"`
	CostStatus        string  `json:"cost_status"` // "provider_reported", "estimated", "unknown"
	TariffVersion     string  `json:"tariff_version,omitempty"`
	ErrorCode         string  `json:"error_code,omitempty"`
	RateLimited       bool    `json:"rate_limited"`
	RetryAfterSeconds int     `json:"retry_after_seconds"`
	CreatedAt         string  `json:"created_at"`
}

// Summary aggregates comparable usage metrics for a user or connection.
// Confirmed, estimated, and unknown-cost events are strictly separated.
type Summary struct {
	Requests          int     `json:"requests"`
	InputTokens       int     `json:"input_tokens"`
	OutputTokens      int     `json:"output_tokens"`
	CachedTokens      int     `json:"cached_tokens"`
	ReasoningTokens   int     `json:"reasoning_tokens"`
	TotalTokens       int     `json:"total_tokens"`
	ASRSeconds        float64 `json:"asr_seconds"`
	ErrorCount        int     `json:"error_count"`
	RateLimitCount    int     `json:"rate_limit_count"`
	ConfirmedCostUSD  float64 `json:"confirmed_cost_usd"`
	EstimatedCostUSD  float64 `json:"estimated_cost_usd"`
	UnknownCostEvents int     `json:"unknown_cost_events"`
}

// Budget defines user or per-connection spending/volume limits.
type Budget struct {
	ID               string  `json:"id"`
	UserID           string  `json:"user_id"`
	ConnectionID     string  `json:"connection_id"`
	MaxRequests      int     `json:"max_requests"`
	MaxTokens        int     `json:"max_tokens"`
	MaxCostUSD       float64 `json:"max_cost_usd"`
	SoftWarnPct      int     `json:"soft_warn_pct"`
	BlockUnknownCost bool    `json:"block_unknown_cost"`
	UpdatedAt        string  `json:"updated_at"`
}

// BudgetCheckResult reports whether a call is allowed, soft-warned, or hard-blocked.
type BudgetCheckResult struct {
	Allowed     bool   `json:"allowed"`
	SoftWarning bool   `json:"soft_warning"`
	Reason      string `json:"reason,omitempty"`
}

// Quota represents a rate/usage window reported by a provider or marked unknown/unsupported.
type Quota struct {
	ID              string  `json:"id"`
	UserID          string  `json:"user_id"`
	ConnectionID    string  `json:"connection_id"`
	WindowName      string  `json:"window_name"` // "5h", "daily", "weekly", "monthly"
	LimitType       string  `json:"limit_type"`
	TotalAmount     float64 `json:"total_amount"`
	UsedAmount      float64 `json:"used_amount"`
	RemainingAmount float64 `json:"remaining_amount"`
	Unit            string  `json:"unit"`
	ResetAt         string  `json:"reset_at"`
	SourceStatus    string  `json:"source_status"` // "provider_reported", "locally_observed", "estimated", "unknown", "stale", "unsupported"
	CheckedAt       string  `json:"checked_at"`
}

// Store manages per-user usage accounting, quotas, and budgets.
type Store struct {
	db *storage.Store
	mu sync.Mutex
}

// NewStore creates a usage Store.
func NewStore(db *storage.Store) *Store {
	return &Store{
		db: db,
	}
}

// RecordEvent persists a usage event scoped to the current user.
func (s *Store) RecordEvent(ctx context.Context, ev Event) error {
	userID := ev.UserID
	if userID == "" {
		userID = domain.UserIDFromContext(ctx)
	}
	if userID == "" {
		return errors.New("user_id required for usage event")
	}
	if ev.ID == "" {
		ev.ID = domain.NewID("usg")
	}
	if ev.RequestCount <= 0 {
		ev.RequestCount = 1
	}
	if ev.CostStatus == "" {
		ev.CostStatus = "unknown"
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rl := 0
	if ev.RateLimited {
		rl = 1
	}
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO usage_events(
			id, user_id, connection_id, provider_preset, model_id, role_name, project_id, task_id,
			request_count, input_tokens, output_tokens, cached_tokens, reasoning_tokens,
			asr_seconds, latency_ms, cost_usd, cost_status, tariff_version,
			error_code, rate_limited, retry_after_seconds, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, userID, ev.ConnectionID, ev.ProviderPreset, ev.ModelID, ev.RoleName, ev.ProjectID, ev.TaskID,
		ev.RequestCount, ev.InputTokens, ev.OutputTokens, ev.CachedTokens, ev.ReasoningTokens,
		ev.ASRSeconds, ev.LatencyMS, ev.CostUSD, ev.CostStatus, ev.TariffVersion,
		ev.ErrorCode, rl, ev.RetryAfterSeconds, ev.CreatedAt,
	)
	return err
}

// Summarize returns aggregated usage for the current user (optionally filtered by connectionID).
func (s *Store) Summarize(ctx context.Context, connectionID string) (Summary, error) {
	userID := domain.UserIDFromContext(ctx)
	query := `
		SELECT
			COALESCE(SUM(request_count), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(reasoning_tokens), 0),
			COALESCE(SUM(asr_seconds), 0),
			COALESCE(SUM(CASE WHEN error_code != '' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(rate_limited), 0),
			COALESCE(SUM(CASE WHEN cost_status = 'provider_reported' THEN cost_usd ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN cost_status = 'estimated' THEN cost_usd ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN cost_status = 'unknown' THEN 1 ELSE 0 END), 0)
		FROM usage_events WHERE user_id = ?`
	args := []any{userID}
	if connectionID != "" {
		query += ` AND connection_id = ?`
		args = append(args, connectionID)
	}
	var sum Summary
	err := s.db.DB().QueryRowContext(ctx, query, args...).Scan(
		&sum.Requests, &sum.InputTokens, &sum.OutputTokens, &sum.CachedTokens, &sum.ReasoningTokens,
		&sum.ASRSeconds, &sum.ErrorCount, &sum.RateLimitCount,
		&sum.ConfirmedCostUSD, &sum.EstimatedCostUSD, &sum.UnknownCostEvents,
	)
	sum.TotalTokens = sum.InputTokens + sum.OutputTokens
	return sum, err
}

// SetBudget upserts a user-level or connection-level budget.
func (s *Store) SetBudget(ctx context.Context, b Budget) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return errors.New("authenticated user context required")
	}
	if b.SoftWarnPct <= 0 || b.SoftWarnPct > 100 {
		b.SoftWarnPct = 80
	}
	bu := 0
	if b.BlockUnknownCost {
		bu = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO user_budgets(id, user_id, connection_id, max_requests, max_tokens, max_cost_usd, soft_warn_pct, block_unknown_cost, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, connection_id) DO UPDATE SET
			max_requests = excluded.max_requests,
			max_tokens = excluded.max_tokens,
			max_cost_usd = excluded.max_cost_usd,
			soft_warn_pct = excluded.soft_warn_pct,
			block_unknown_cost = excluded.block_unknown_cost,
			updated_at = excluded.updated_at`,
		domain.NewID("bdg"), userID, b.ConnectionID, b.MaxRequests, b.MaxTokens, b.MaxCostUSD, b.SoftWarnPct, bu, now,
	)
	return err
}

// GetBudget fetches the budget for user (or connectionID if non-empty).
func (s *Store) GetBudget(ctx context.Context, connectionID string) (Budget, bool, error) {
	userID := domain.UserIDFromContext(ctx)
	var b Budget
	var bu int
	err := s.db.DB().QueryRowContext(ctx, `
		SELECT id, user_id, connection_id, max_requests, max_tokens, max_cost_usd, soft_warn_pct, block_unknown_cost, updated_at
		FROM user_budgets WHERE user_id = ? AND connection_id = ?`,
		userID, connectionID,
	).Scan(&b.ID, &b.UserID, &b.ConnectionID, &b.MaxRequests, &b.MaxTokens, &b.MaxCostUSD, &b.SoftWarnPct, &bu, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Budget{}, false, nil
	}
	if err != nil {
		return Budget{}, false, err
	}
	b.BlockUnknownCost = bu != 0
	return b, true, nil
}

// CheckBudget evaluates whether a call is allowed under the user's/connection's budget.
func (s *Store) CheckBudget(ctx context.Context, connectionID, costStatus string) (BudgetCheckResult, error) {
	b, ok, err := s.GetBudget(ctx, connectionID)
	if err != nil || !ok {
		if connectionID != "" {
			b, ok, err = s.GetBudget(ctx, "")
		}
		if err != nil || !ok {
			return BudgetCheckResult{Allowed: true}, err
		}
	}
	if b.BlockUnknownCost && costStatus == "unknown" {
		return BudgetCheckResult{Allowed: false, Reason: "blocked by strict policy: unknown cost tariff"}, nil
	}
	sum, err := s.Summarize(ctx, b.ConnectionID)
	if err != nil {
		return BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
	}
	if b.MaxRequests > 0 && sum.Requests >= b.MaxRequests {
		return BudgetCheckResult{Allowed: false, Reason: "request budget exhausted"}, nil
	}
	if b.MaxTokens > 0 && sum.TotalTokens >= b.MaxTokens {
		return BudgetCheckResult{Allowed: false, Reason: "token budget exhausted"}, nil
	}
	spent := sum.ConfirmedCostUSD + sum.EstimatedCostUSD
	if b.MaxCostUSD > 0 && spent >= b.MaxCostUSD {
		return BudgetCheckResult{Allowed: false, Reason: "cost budget exhausted"}, nil
	}

	soft := false
	pct := float64(b.SoftWarnPct) / 100.0
	if b.MaxRequests > 0 && float64(sum.Requests) >= float64(b.MaxRequests)*pct {
		soft = true
	}
	if b.MaxTokens > 0 && float64(sum.TotalTokens) >= float64(b.MaxTokens)*pct {
		soft = true
	}
	if b.MaxCostUSD > 0 && spent >= b.MaxCostUSD*pct {
		soft = true
	}
	return BudgetCheckResult{Allowed: true, SoftWarning: soft}, nil
}

// PruneOldEvents removes usage events older than retentionDays.
func (s *Store) PruneOldEvents(ctx context.Context, retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		retentionDays = 90
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays).Format(time.RFC3339Nano)
	res, err := s.db.DB().ExecContext(ctx, `DELETE FROM usage_events WHERE created_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ReserveBudget atomically checks both the user-level and connection-level budgets in SQLite
// (including persisted in-flight reservations) and reserves one request slot if allowed.
func (s *Store) ReserveBudget(ctx context.Context, connectionID, costStatus string) (string, BudgetCheckResult, error) {
	return s.ReserveBudgetWithEstimate(ctx, connectionID, costStatus, 0, 0)
}

// ReserveBudgetWithEstimate atomically checks user and connection budgets and reserves request/token/cost capacity in SQLite.
func (s *Store) ReserveBudgetWithEstimate(ctx context.Context, connectionID, costStatus string, estTokens int, estCostUSD float64) (string, BudgetCheckResult, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return "", BudgetCheckResult{Allowed: true}, nil
	}
	if estTokens < 0 {
		estTokens = 0
	}
	if estCostUSD < 0 {
		estCostUSD = 0
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return "", BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
	}
	defer tx.Rollback()

	loadBudget := func(connID string) (Budget, bool, error) {
		var b Budget
		var bu int
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, connection_id, max_requests, max_tokens, max_cost_usd, soft_warn_pct, block_unknown_cost, updated_at
			FROM user_budgets WHERE user_id = ? AND connection_id = ?`,
			userID, connID,
		).Scan(&b.ID, &b.UserID, &b.ConnectionID, &b.MaxRequests, &b.MaxTokens, &b.MaxCostUSD, &b.SoftWarnPct, &bu, &b.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return Budget{}, false, nil
		}
		if err != nil {
			return Budget{}, false, err
		}
		b.BlockUnknownCost = bu != 0
		return b, true, nil
	}

	var budgets []Budget
	if ub, ok, bErr := loadBudget(""); bErr != nil {
		return "", BudgetCheckResult{Allowed: false, Reason: bErr.Error()}, bErr
	} else if ok {
		budgets = append(budgets, ub)
	}
	if connectionID != "" {
		if cb, ok, bErr := loadBudget(connectionID); bErr != nil {
			return "", BudgetCheckResult{Allowed: false, Reason: bErr.Error()}, bErr
		} else if ok {
			budgets = append(budgets, cb)
		}
	}

	softWarn := false
	for _, b := range budgets {
		if b.BlockUnknownCost && costStatus == "unknown" {
			return "", BudgetCheckResult{Allowed: false, Reason: "blocked by strict policy: unknown cost tariff"}, nil
		}
		evQ := `
			SELECT
				COALESCE(SUM(request_count), 0),
				COALESCE(SUM(input_tokens + output_tokens), 0),
				COALESCE(SUM(CASE WHEN cost_status IN ('provider_reported','estimated') THEN cost_usd ELSE 0 END), 0)
			FROM usage_events WHERE user_id = ?`
		evArgs := []any{userID}
		resQ := `
			SELECT
				COALESCE(SUM(reserved_requests), 0),
				COALESCE(SUM(reserved_tokens), 0),
				COALESCE(SUM(reserved_cost_usd), 0)
			FROM budget_reservations WHERE user_id = ? AND status = 'reserved'`
		resArgs := []any{userID}
		if b.ConnectionID != "" {
			evQ += ` AND connection_id = ?`
			evArgs = append(evArgs, b.ConnectionID)
			resQ += ` AND connection_id = ?`
			resArgs = append(resArgs, b.ConnectionID)
		}

		var usedReq, usedTok int
		var usedCost float64
		if err := tx.QueryRowContext(ctx, evQ, evArgs...).Scan(&usedReq, &usedTok, &usedCost); err != nil {
			return "", BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
		}
		var resReq, resTok int
		var resCost float64
		if err := tx.QueryRowContext(ctx, resQ, resArgs...).Scan(&resReq, &resTok, &resCost); err != nil {
			return "", BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
		}

		if b.MaxRequests > 0 && usedReq+resReq >= b.MaxRequests {
			return "", BudgetCheckResult{Allowed: false, Reason: "request budget exhausted"}, nil
		}
		if b.MaxTokens > 0 {
			if usedTok+resTok >= b.MaxTokens || (estTokens > 0 && usedTok+resTok+estTokens > b.MaxTokens) {
				return "", BudgetCheckResult{Allowed: false, Reason: "token budget exhausted"}, nil
			}
		}
		if b.MaxCostUSD > 0 {
			if usedCost+resCost >= b.MaxCostUSD || (estCostUSD > 0 && usedCost+resCost+estCostUSD > b.MaxCostUSD) {
				return "", BudgetCheckResult{Allowed: false, Reason: "cost budget exhausted"}, nil
			}
		}

		pct := float64(b.SoftWarnPct) / 100.0
		if b.SoftWarnPct <= 0 {
			pct = 0.8
		}
		if b.MaxRequests > 0 && float64(usedReq+resReq+1) >= float64(b.MaxRequests)*pct {
			softWarn = true
		}
		if b.MaxTokens > 0 && float64(usedTok+resTok+estTokens) >= float64(b.MaxTokens)*pct {
			softWarn = true
		}
		if b.MaxCostUSD > 0 && (usedCost+resCost+estCostUSD) >= b.MaxCostUSD*pct {
			softWarn = true
		}
	}

	resID := domain.NewID("resv")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO budget_reservations(id, user_id, connection_id, reserved_requests, reserved_tokens, reserved_cost_usd, status, created_at, updated_at)
		VALUES (?, ?, ?, 1, ?, ?, 'reserved', ?, ?)`,
		resID, userID, connectionID, estTokens, estCostUSD, now, now,
	); err != nil {
		return "", BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
	}
	if err := tx.Commit(); err != nil {
		return "", BudgetCheckResult{Allowed: false, Reason: err.Error()}, err
	}
	return resID, BudgetCheckResult{Allowed: true, SoftWarning: softWarn}, nil
}

// CommitReservation atomically marks reservationID as committed (idempotent) and records ev in SQLite.
func (s *Store) CommitReservation(ctx context.Context, reservationID string, ev Event) error {
	cleanCtx := context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.DB().BeginTx(cleanCtx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if reservationID != "" {
		var ownerID string
		_ = tx.QueryRowContext(cleanCtx, `SELECT user_id FROM budget_reservations WHERE id = ?`, reservationID).Scan(&ownerID)
		res, err := tx.ExecContext(cleanCtx,
			`UPDATE budget_reservations SET status = 'committed', updated_at = ? WHERE id = ? AND status = 'reserved'`,
			now, reservationID,
		)
		if err != nil {
			return err
		}
		if rows, _ := res.RowsAffected(); rows == 0 {
			// Already committed or invalid reservation: prevent double-counting.
			return nil
		}
		if ev.UserID == "" {
			ev.UserID = ownerID
		}
	}
	if ev.UserID == "" {
		ev.UserID = domain.UserIDFromContext(cleanCtx)
	}
	if ev.UserID == "" {
		return errors.New("user_id required for usage event")
	}
	if ev.ID == "" {
		ev.ID = domain.NewID("usg")
	}
	if ev.RequestCount <= 0 {
		ev.RequestCount = 1
	}
	if ev.CostStatus == "" {
		ev.CostStatus = "unknown"
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = now
	}
	rl := 0
	if ev.RateLimited {
		rl = 1
	}
	if _, err := tx.ExecContext(cleanCtx, `
		INSERT INTO usage_events(
			id, user_id, connection_id, provider_preset, model_id, role_name, project_id, task_id,
			request_count, input_tokens, output_tokens, cached_tokens, reasoning_tokens,
			asr_seconds, latency_ms, cost_usd, cost_status, tariff_version,
			error_code, rate_limited, retry_after_seconds, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.UserID, ev.ConnectionID, ev.ProviderPreset, ev.ModelID, ev.RoleName, ev.ProjectID, ev.TaskID,
		ev.RequestCount, ev.InputTokens, ev.OutputTokens, ev.CachedTokens, ev.ReasoningTokens,
		ev.ASRSeconds, ev.LatencyMS, ev.CostUSD, ev.CostStatus, ev.TariffVersion,
		ev.ErrorCode, rl, ev.RetryAfterSeconds, ev.CreatedAt,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertQuota saves or updates a provider/subscription quota window for the current user.
func (s *Store) UpsertQuota(ctx context.Context, q Quota) error {
	userID := q.UserID
	if userID == "" {
		userID = domain.UserIDFromContext(ctx)
	}
	if userID == "" {
		return errors.New("authenticated user context required")
	}
	if q.ID == "" {
		q.ID = domain.NewID("qta")
	}
	if q.SourceStatus == "" {
		q.SourceStatus = "unknown"
	}
	if q.CheckedAt == "" {
		q.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO provider_quotas(id, user_id, connection_id, window_name, limit_type, total_amount, used_amount, remaining_amount, unit, reset_at, source_status, checked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, connection_id, window_name) DO UPDATE SET
			limit_type = excluded.limit_type,
			total_amount = excluded.total_amount,
			used_amount = excluded.used_amount,
			remaining_amount = excluded.remaining_amount,
			unit = excluded.unit,
			reset_at = excluded.reset_at,
			source_status = excluded.source_status,
			checked_at = excluded.checked_at`,
		q.ID, userID, q.ConnectionID, q.WindowName, q.LimitType, q.TotalAmount, q.UsedAmount, q.RemainingAmount, q.Unit, q.ResetAt, q.SourceStatus, q.CheckedAt,
	)
	return err
}

// ListQuotas returns recorded quota windows for the current user (optionally filtered by connectionID).
func (s *Store) ListQuotas(ctx context.Context, connectionID string) ([]Quota, error) {
	userID := domain.UserIDFromContext(ctx)
	query := `
		SELECT id, user_id, connection_id, window_name, limit_type, total_amount, used_amount, remaining_amount, unit, reset_at, source_status, checked_at
		FROM provider_quotas WHERE user_id = ?`
	args := []any{userID}
	if connectionID != "" {
		query += ` AND connection_id = ?`
		args = append(args, connectionID)
	}
	query += ` ORDER BY checked_at DESC`
	rows, err := s.db.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Quota
	for rows.Next() {
		var q Quota
		if err := rows.Scan(&q.ID, &q.UserID, &q.ConnectionID, &q.WindowName, &q.LimitType, &q.TotalAmount, &q.UsedAmount, &q.RemainingAmount, &q.Unit, &q.ResetAt, &q.SourceStatus, &q.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// RecordProviderTiming records attempt and queue telemetry without input or output data.
func (s *Store) RecordProviderTiming(ctx context.Context, connectionID, modelID string, attempts int, waitMS int64) {
	s.db.RecordAudit(context.WithoutCancel(ctx), "provider", "http_attempts", "runtime", "provider_connection", connectionID, "recorded",
		map[string]any{"model_id": modelID, "request_count": attempts, "wait_ms": waitMS})
}

// CompleteProviderRequest settles each HTTP attempt against the existing budget.
// Token usage belongs to the final response; earlier attempts only consume requests.
func (s *Store) CompleteProviderRequest(ctx context.Context, initial string, a providerhttp.Attempts, ev Event) {
	s.RecordProviderTiming(ctx, ev.ConnectionID, ev.ModelID, a.Count, a.Wait.Milliseconds())
	ctx = context.WithoutCancel(ctx)
	if a.Count == 0 {
		if initial != "" {
			_, _ = s.db.DB().ExecContext(ctx, `UPDATE budget_reservations SET status='released', updated_at=? WHERE id=? AND user_id=? AND status='reserved'`,
				time.Now().UTC().Format(time.RFC3339Nano), initial, domain.UserIDFromContext(ctx))
		}
		return
	}
	ids := append([]string{initial}, a.RetryReservations...)
	for _, id := range ids[:len(ids)-1] {
		retry := ev
		retry.ErrorCode, retry.RequestCount = "retried", 1
		retry.InputTokens, retry.OutputTokens, retry.CachedTokens, retry.ReasoningTokens = 0, 0, 0, 0
		retry.LatencyMS, retry.CostUSD = 0, 0
		_ = s.CommitReservation(ctx, id, retry)
	}
	ev.RequestCount = a.Count - len(ids) + 1
	ev.RateLimited = ev.RateLimited || a.RateLimited
	ev.RetryAfterSeconds = int(a.RetryAfter.Seconds())
	_ = s.CommitReservation(ctx, ids[len(ids)-1], ev)
}

// TrackProviderRequest binds additional budget reservations to retries of an already
// reserved request.
func (s *Store) TrackProviderRequest(ctx context.Context, connID string, estTokens int) (context.Context, *providerhttp.Attempts) {
	ctx, a := providerhttp.Track(ctx)
	a.ReserveRetry = func(ctx context.Context) (string, error) {
		id, b, err := s.ReserveBudgetWithEstimate(ctx, connID, "unknown", estTokens, 0)
		if !b.Allowed && err == nil {
			err = providerhttp.ErrRetryBudget
		}
		return id, err
	}
	return ctx, a
}
