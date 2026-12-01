package decision

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

const (
	DefaultCloudflareDailyAllowance = 10000.0
	DefaultCloudflareUsageLimitPct  = 80.0
	CloudflareWarningThresholdPct   = 90.0
)

var (
	ErrDailyBudgetReached = errors.New("cloudflare daily neuron budget reached")
	ErrUnknownModelTariff = errors.New("cloudflare model tariff is unknown and must be configured")
)

// CloudflareTariff defines Neuron cost and model metadata parameters for a Cloudflare Workers AI decision model.
type CloudflareTariff struct {
	ModelID               string   `json:"model_id"`
	ModelSelector         string   `json:"model_selector,omitempty"`
	ContextWindow         int      `json:"context_window,omitempty"`
	MaxQuestions          int      `json:"max_questions,omitempty"`
	Capabilities          []string `json:"capabilities,omitempty"`
	NeuronsPer1KInput     float64  `json:"neurons_per_1k_input"`
	NeuronsPer1KOutput    float64  `json:"neurons_per_1k_output"`
	NeuronsPerRequestBase float64  `json:"neurons_per_request_base,omitempty"`
	Known                 bool     `json:"known"`
	Source                string   `json:"source,omitempty"`
}

// DefaultCloudflareTariffs returns known official Neuron conversion rates.
// Models without confirmed pricing are marked Known=false and never inherit Clef Flash rates.
func DefaultCloudflareTariffs() map[string]CloudflareTariff {
	return map[string]CloudflareTariff{
		"@cf/cloudflare/clef-flash": {
			ModelID:           "@cf/cloudflare/clef-flash",
			ModelSelector:     "clef-flash",
			ContextWindow:     24576,
			MaxQuestions:      64,
			Capabilities:      []string{"noul", "choice", "score", "text", "json", "multimodal_image"},
			NeuronsPer1KInput: 3.4545, // $0.038 / 1M input tokens at $0.011 / 1K Neurons
			Known:             true,
			Source:            "official_docs",
		},
		"@cf/cloudflare/clef-omni": {
			ModelID:           "@cf/cloudflare/clef-omni",
			ModelSelector:     "clef-omni",
			ContextWindow:     24576,
			MaxQuestions:      64,
			Capabilities:      []string{"noul", "choice", "score", "text", "json", "multimodal_image", "multimodal_audio", "multimodal_video"},
			NeuronsPer1KInput: 13.636, // $0.150 / 1M input tokens at $0.011 / 1K Neurons
			Known:             true,
			Source:            "official_docs",
		},
		"@cf/cloudflare/clef": {
			ModelID:       "@cf/cloudflare/clef",
			ModelSelector: "clef",
			ContextWindow: 24576,
			MaxQuestions:  64,
			Capabilities:  []string{"noul", "choice", "score", "text", "json", "multimodal_image"},
			Known:         false,
			Source:        "unknown",
		},
	}
}

// EstimateNeurons computes a conservative Neuron estimate from approximate token counts.
func (t CloudflareTariff) EstimateNeurons(inputTokens, outputTokens int) (float64, error) {
	if !t.Known || (t.NeuronsPer1KInput <= 0 && t.NeuronsPer1KOutput <= 0 && t.NeuronsPerRequestBase <= 0) {
		return 0, fmt.Errorf("%w: %s", ErrUnknownModelTariff, t.ModelID)
	}
	if inputTokens < 1 {
		inputTokens = 1
	}
	if outputTokens < 0 {
		outputTokens = 0
	}
	est := t.NeuronsPerRequestBase +
		(float64(inputTokens)/1000.0)*t.NeuronsPer1KInput +
		(float64(outputTokens)/1000.0)*t.NeuronsPer1KOutput
	if est < 0.01 {
		est = 0.01
	}
	return math.Round(est*10000) / 10000, nil
}

// BudgetPolicy configures daily Cloudflare Neuron limits.
type BudgetPolicy struct {
	DailyAllowance float64 `json:"daily_allowance_neurons"`
	UsageLimitPct  float64 `json:"usage_limit_pct"`
	PaidOverflow   bool    `json:"paid_overflow"`
}

func NormalizeBudgetPolicy(p BudgetPolicy) BudgetPolicy {
	if p.DailyAllowance <= 0 {
		p.DailyAllowance = DefaultCloudflareDailyAllowance
	}
	if p.UsageLimitPct <= 0 || p.UsageLimitPct > 100 {
		p.UsageLimitPct = DefaultCloudflareUsageLimitPct
	}
	return p
}

func (p BudgetPolicy) EffectiveBudget() float64 {
	norm := NormalizeBudgetPolicy(p)
	return norm.DailyAllowance * (norm.UsageLimitPct / 100.0)
}

type BudgetReservation struct {
	AccountID        string
	UTCDate          string
	EstimatedNeurons float64
}

type BudgetStatus struct {
	AccountID           string  `json:"account_id"`
	UTCDate             string  `json:"utc_date"`
	NextResetUTC        string  `json:"next_reset_utc"`
	DailyAllowance      float64 `json:"daily_allowance_neurons"`
	UsageLimitPct       float64 `json:"usage_limit_pct"`
	EffectiveBudget     float64 `json:"effective_budget_neurons"`
	UsedNeurons         float64 `json:"used_neurons"`
	ReservedNeurons     float64 `json:"reserved_neurons"`
	RemainingNeurons    float64 `json:"remaining_neurons"`
	UsagePctOfEffective float64 `json:"usage_pct_of_effective"`
	Warning90Pct        bool    `json:"warning_90_pct"`
	BudgetReached       bool    `json:"budget_reached"`
	PaidOverflow        bool    `json:"paid_overflow"`
	EstimatedRequests   int64   `json:"estimated_requests"`
	ActualRequests      int64   `json:"actual_requests"`
	EstimatedOnly       bool    `json:"estimated_only"`
}

// BudgetTracker persists and atomically enforces per-account daily Cloudflare Neuron budgets in SQLite.
type BudgetTracker struct {
	db    *sql.DB
	mu    sync.Mutex
	nowFn func() time.Time
}

func NewBudgetTracker(db *sql.DB) *BudgetTracker {
	return &BudgetTracker{
		db:    db,
		nowFn: time.Now,
	}
}

func (b *BudgetTracker) SetNowFunc(fn func() time.Time) {
	if b == nil || fn == nil {
		return
	}
	b.mu.Lock()
	b.nowFn = fn
	b.mu.Unlock()
}

func (b *BudgetTracker) utcDayAndNextReset() (string, string, string) {
	now := b.nowFn().UTC()
	utcDate := now.Format("2006-01-02")
	nextReset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	return utcDate, nextReset.Format(time.RFC3339), now.Format(time.RFC3339)
}

// Reserve atomically checks remaining budget and reserves estimated Neurons before a Cloudflare request.
func (b *BudgetTracker) Reserve(ctx context.Context, accountID string, estNeurons float64, policy BudgetPolicy) (BudgetReservation, error) {
	if b == nil || b.db == nil {
		return BudgetReservation{}, errors.New("budget tracker unavailable")
	}
	if accountID == "" {
		return BudgetReservation{}, errors.New("cloudflare account_id is required for budget tracking")
	}
	if estNeurons <= 0 {
		estNeurons = 0.01
	}
	policy = NormalizeBudgetPolicy(policy)
	effective := policy.EffectiveBudget()

	b.mu.Lock()
	defer b.mu.Unlock()

	utcDate, _, nowTS := b.utcDayAndNextReset()
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return BudgetReservation{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO cloudflare_budget_daily (account_id, utc_date, reserved_neurons, used_neurons, estimated_requests, actual_requests, updated_at)
		VALUES (?, ?, 0, 0, 0, 0, ?)`, accountID, utcDate, nowTS); err != nil {
		return BudgetReservation{}, err
	}

	var reserved, used float64
	if err := tx.QueryRowContext(ctx, `
		SELECT reserved_neurons, used_neurons
		FROM cloudflare_budget_daily
		WHERE account_id = ? AND utc_date = ?`, accountID, utcDate).Scan(&reserved, &used); err != nil {
		return BudgetReservation{}, err
	}

	if !policy.PaidOverflow && (used+reserved+estNeurons > effective+1e-9) {
		return BudgetReservation{}, ErrDailyBudgetReached
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE cloudflare_budget_daily
		SET reserved_neurons = reserved_neurons + ?, updated_at = ?
		WHERE account_id = ? AND utc_date = ?`, estNeurons, nowTS, accountID, utcDate); err != nil {
		return BudgetReservation{}, err
	}

	if err := tx.Commit(); err != nil {
		return BudgetReservation{}, err
	}
	return BudgetReservation{
		AccountID:        accountID,
		UTCDate:          utcDate,
		EstimatedNeurons: estNeurons,
	}, nil
}

// Commit finalizes a reservation with actual (if available) or estimated Neuron usage.
func (b *BudgetTracker) Commit(ctx context.Context, res BudgetReservation, actualNeurons *float64) error {
	if b == nil || b.db == nil || res.AccountID == "" || res.UTCDate == "" {
		return nil
	}
	consumed := res.EstimatedNeurons
	estInc, actInc := int64(1), int64(0)
	if actualNeurons != nil && *actualNeurons >= 0 {
		consumed = *actualNeurons
		estInc, actInc = 0, 1
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	_, _, nowTS := b.utcDayAndNextReset()
	_, err := b.db.ExecContext(ctx, `
		UPDATE cloudflare_budget_daily
		SET reserved_neurons = MAX(0, reserved_neurons - ?),
		    used_neurons = used_neurons + ?,
		    estimated_requests = estimated_requests + ?,
		    actual_requests = actual_requests + ?,
		    updated_at = ?
		WHERE account_id = ? AND utc_date = ?`,
		res.EstimatedNeurons, consumed, estInc, actInc, nowTS, res.AccountID, res.UTCDate)
	return err
}

// Release frees a reservation when a request failed before consuming Cloudflare compute.
func (b *BudgetTracker) Release(ctx context.Context, res BudgetReservation) error {
	if b == nil || b.db == nil || res.AccountID == "" || res.UTCDate == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _, nowTS := b.utcDayAndNextReset()
	_, err := b.db.ExecContext(ctx, `
		UPDATE cloudflare_budget_daily
		SET reserved_neurons = MAX(0, reserved_neurons - ?),
		    updated_at = ?
		WHERE account_id = ? AND utc_date = ?`,
		res.EstimatedNeurons, nowTS, res.AccountID, res.UTCDate)
	return err
}

// Status returns current UTC-day consumption, remaining budget, warning flags, and next reset time.
func (b *BudgetTracker) Status(ctx context.Context, accountID string, policy BudgetPolicy) (BudgetStatus, error) {
	policy = NormalizeBudgetPolicy(policy)
	effective := policy.EffectiveBudget()
	utcDate, nextReset, _ := b.utcDayAndNextReset()
	out := BudgetStatus{
		AccountID:        accountID,
		UTCDate:          utcDate,
		NextResetUTC:     nextReset,
		DailyAllowance:   policy.DailyAllowance,
		UsageLimitPct:    policy.UsageLimitPct,
		EffectiveBudget:  effective,
		RemainingNeurons: effective,
		PaidOverflow:     policy.PaidOverflow,
	}
	if b == nil || b.db == nil || accountID == "" {
		return out, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	var reserved, used float64
	var estReq, actReq int64
	err := b.db.QueryRowContext(ctx, `
		SELECT reserved_neurons, used_neurons, estimated_requests, actual_requests
		FROM cloudflare_budget_daily
		WHERE account_id = ? AND utc_date = ?`, accountID, utcDate).Scan(&reserved, &used, &estReq, &actReq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out.ReservedNeurons = math.Round(reserved*10000) / 10000
	out.UsedNeurons = math.Round(used*10000) / 10000
	out.EstimatedRequests = estReq
	out.ActualRequests = actReq
	out.EstimatedOnly = estReq > 0 && actReq == 0
	rem := effective - (used + reserved)
	if rem < 0 {
		rem = 0
	}
	out.RemainingNeurons = math.Round(rem*10000) / 10000
	if effective > 0 {
		out.UsagePctOfEffective = math.Round(((used+reserved)/effective)*10000) / 100
	}
	out.Warning90Pct = out.UsagePctOfEffective >= CloudflareWarningThresholdPct
	out.BudgetReached = !policy.PaidOverflow && (used+reserved >= effective-1e-9)
	return out, nil
}
