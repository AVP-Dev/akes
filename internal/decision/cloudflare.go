package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultCloudflareBaseURL       = "https://api.cloudflare.com/client/v4"
	DefaultCloudflareModelID       = "@cf/cloudflare/clef-flash"
	DefaultCloudflareModelSelector = "clef-flash"
	DefaultCloudflareContextWindow = 24576
	DefaultCloudflareMaxQuestions  = 64
	DefaultCloudflareTimeout       = 5000 * time.Millisecond
	DefaultCloudflareMaxConcurrent = 4
	DefaultCircuitBreakerThreshold = 3
	DefaultCircuitBreakerCooldown  = 30 * time.Second
)

type ProviderState string

const (
	StateReady                  ProviderState = "ready"
	StateNotConfigured          ProviderState = "not_configured"
	StateAuthFailed             ProviderState = "auth_failed"
	StateModelUnavailable       ProviderState = "model_unavailable"
	StateRateLimited            ProviderState = "rate_limited"
	StateDailyBudgetReached     ProviderState = "daily_budget_reached"
	StateProviderQuotaExceeded  ProviderState = "provider_quota_exceeded"
	StateTemporarilyUnavailable ProviderState = "temporarily_unavailable"
	StateTimeout                ProviderState = "timeout"
	StateInvalidResponse        ProviderState = "invalid_response"
	StateDisabled               ProviderState = "disabled"
)

type CloudflareCatalogEntry struct {
	ID            string           `json:"id"`
	ModelSelector string           `json:"model_selector"`
	Name          string           `json:"name"`
	Recommended   bool             `json:"recommended,omitempty"`
	Description   string           `json:"description,omitempty"`
	ContextWindow int              `json:"context_window"`
	MaxQuestions  int              `json:"max_questions"`
	Capabilities  []string         `json:"capabilities,omitempty"`
	Pricing       CloudflareTariff `json:"pricing"`
	Source        string           `json:"source,omitempty"` // "builtin", "api", "custom"
	TariffKnown   bool             `json:"tariff_known"`
}

// BuiltinCloudflareCatalog returns the built-in Cloudflare decision model catalog.
func BuiltinCloudflareCatalog() []CloudflareCatalogEntry {
	tariffs := DefaultCloudflareTariffs()
	return []CloudflareCatalogEntry{
		{
			ID:            "@cf/cloudflare/clef-flash",
			ModelSelector: "clef-flash",
			Name:          "Clef Flash",
			Recommended:   true,
			Description:   "Fast 9B multimodal decision model (Recommended)",
			ContextWindow: 24576,
			MaxQuestions:  64,
			Capabilities:  []string{"noul", "choice", "score", "text", "json", "multimodal_image"},
			Pricing:       tariffs["@cf/cloudflare/clef-flash"],
			Source:        "builtin",
			TariffKnown:   true,
		},
		{
			ID:            "@cf/cloudflare/clef",
			ModelSelector: "clef",
			Name:          "Clef",
			Description:   "Cloudflare Workers AI decision model",
			ContextWindow: 24576,
			MaxQuestions:  64,
			Capabilities:  []string{"noul", "choice", "score", "text", "json", "multimodal_image"},
			Pricing:       tariffs["@cf/cloudflare/clef"],
			Source:        "builtin",
			TariffKnown:   false,
		},
		{
			ID:            "@cf/cloudflare/clef-omni",
			ModelSelector: "clef-omni",
			Name:          "Clef Omni",
			Description:   "High-capacity multimodal decision model",
			ContextWindow: 24576,
			MaxQuestions:  64,
			Capabilities:  []string{"noul", "choice", "score", "text", "json", "multimodal_image", "multimodal_audio", "multimodal_video"},
			Pricing:       tariffs["@cf/cloudflare/clef-omni"],
			Source:        "builtin",
			TariffKnown:   true,
		},
	}
}

type CloudflareConfig struct {
	Enabled        bool
	AccountID      string
	APIToken       string
	ModelID        string
	ModelSelector  string // Required "model" field in System One JSON body, separate from ModelID
	ContextWindow  int
	MaxQuestions   int
	BaseURL        string
	Timeout        time.Duration
	MaxConcurrent  int
	BudgetPolicy   BudgetPolicy
	Tariffs        map[string]CloudflareTariff
	HTTPClient     *http.Client
	BudgetTracker  *BudgetTracker
	RedactFunc     func(string) string
	BreakerMaxFail int
	BreakerCool    time.Duration
}

type CloudflareStatus struct {
	State              ProviderState `json:"state"`
	LastError          string        `json:"last_error,omitempty"`
	ModelID            string        `json:"model_id"`
	CircuitOpen        bool          `json:"circuit_open"`
	CircuitResetAt     string        `json:"circuit_reset_at,omitempty"`
	ConsecutiveFailure int           `json:"consecutive_failures"`
}

// CloudflareProvider implements decision.ModelProvider using Cloudflare Workers AI System One API.
type CloudflareProvider struct {
	mu     sync.RWMutex
	cfg    CloudflareConfig
	client *http.Client
	sem    chan struct{}
	budget *BudgetTracker
	closed bool

	stateMu        sync.Mutex
	state          ProviderState
	lastError      string
	consecFailures int
	circuitOpenAt  time.Time
	halfOpenProbe  bool
}

func NewCloudflareProvider(cfg CloudflareConfig) *CloudflareProvider {
	p := &CloudflareProvider{
		budget: cfg.BudgetTracker,
	}
	p.Reconfigure(cfg)
	return p
}

// Reconfigure updates Cloudflare settings and credentials in-place without restarting AKES.
func (p *CloudflareProvider) Reconfigure(cfg CloudflareConfig) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = DefaultCloudflareBaseURL
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if strings.TrimSpace(cfg.ModelID) == "" {
		cfg.ModelID = DefaultCloudflareModelID
	}
	if strings.TrimSpace(cfg.ModelSelector) == "" {
		cfg.ModelSelector = strings.TrimPrefix(cfg.ModelID, "@cf/cloudflare/")
	}
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = DefaultCloudflareContextWindow
	}
	if cfg.MaxQuestions <= 0 || cfg.MaxQuestions > DefaultCloudflareMaxQuestions {
		cfg.MaxQuestions = DefaultCloudflareMaxQuestions
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultCloudflareTimeout
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultCloudflareMaxConcurrent
	}
	if cfg.BreakerMaxFail <= 0 {
		cfg.BreakerMaxFail = DefaultCircuitBreakerThreshold
	}
	if cfg.BreakerCool <= 0 {
		cfg.BreakerCool = DefaultCircuitBreakerCooldown
	}
	cfg.BudgetPolicy = NormalizeBudgetPolicy(cfg.BudgetPolicy)
	if len(cfg.Tariffs) == 0 {
		cfg.Tariffs = DefaultCloudflareTariffs()
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: cfg.Timeout + 2*time.Second}
	}

	p.mu.Lock()
	p.cfg = cfg
	p.client = client
	p.sem = make(chan struct{}, cfg.MaxConcurrent)
	if cfg.BudgetTracker != nil {
		p.budget = cfg.BudgetTracker
	}
	p.mu.Unlock()

	p.stateMu.Lock()
	p.consecFailures = 0
	p.circuitOpenAt = time.Time{}
	p.halfOpenProbe = false
	p.lastError = ""
	if !cfg.Enabled {
		p.state = StateDisabled
	} else if strings.TrimSpace(cfg.AccountID) == "" || strings.TrimSpace(cfg.APIToken) == "" {
		p.state = StateNotConfigured
	} else if _, ok := p.lookupTariffLocked(cfg); !ok {
		p.state = StateModelUnavailable
		p.lastError = fmt.Sprintf("tariff for model %s is not configured", cfg.ModelID)
	} else {
		p.state = StateReady
	}
	p.stateMu.Unlock()
}

func (p *CloudflareProvider) lookupTariffLocked(cfg CloudflareConfig) (CloudflareTariff, bool) {
	t, ok := cfg.Tariffs[cfg.ModelID]
	if !ok {
		return CloudflareTariff{}, false
	}
	if !t.Known || (t.NeuronsPer1KInput <= 0 && t.NeuronsPer1KOutput <= 0 && t.NeuronsPerRequestBase <= 0) {
		return t, false
	}
	return t, true
}

func (p *CloudflareProvider) Capabilities() map[Capability]bool {
	return map[Capability]bool{
		ChoiceCapability: true,
		ScoreCapability:  true,
		NoulCapability:   true,
	}
}

func (p *CloudflareProvider) IsWarm() bool {
	st := p.Status()
	return st.State == StateReady
}

func (p *CloudflareProvider) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

func (p *CloudflareProvider) Status() CloudflareStatus {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()

	p.stateMu.Lock()
	defer p.stateMu.Unlock()

	st := CloudflareStatus{
		State:              p.state,
		LastError:          p.lastError,
		ModelID:            cfg.ModelID,
		ConsecutiveFailure: p.consecFailures,
	}
	if !p.circuitOpenAt.IsZero() {
		resetAt := p.circuitOpenAt.Add(cfg.BreakerCool)
		if time.Now().Before(resetAt) {
			st.CircuitOpen = true
			st.CircuitResetAt = resetAt.UTC().Format(time.RFC3339)
		}
	}
	if cfg.Enabled && p.budget != nil && cfg.AccountID != "" {
		if bStat, err := p.budget.Status(context.Background(), cfg.AccountID, cfg.BudgetPolicy); err == nil && bStat.BudgetReached {
			st.State = StateDailyBudgetReached
		}
	}
	return st
}

func (p *CloudflareProvider) redact(msg string) string {
	p.mu.RLock()
	fn := p.cfg.RedactFunc
	tok := p.cfg.APIToken
	p.mu.RUnlock()
	if tok != "" {
		msg = strings.ReplaceAll(msg, tok, "[REDACTED]")
	}
	if fn != nil {
		msg = fn(msg)
	}
	return msg
}

func (p *CloudflareProvider) allowCircuit(cfg CloudflareConfig) error {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	if p.circuitOpenAt.IsZero() {
		return nil
	}
	if time.Since(p.circuitOpenAt) >= cfg.BreakerCool {
		if !p.halfOpenProbe {
			p.halfOpenProbe = true
			return nil
		}
		return errors.New("cloudflare circuit breaker half-open probe in progress")
	}
	return fmt.Errorf("cloudflare circuit breaker open until %s", p.circuitOpenAt.Add(cfg.BreakerCool).UTC().Format(time.RFC3339))
}

func (p *CloudflareProvider) recordSuccess() {
	p.stateMu.Lock()
	p.consecFailures = 0
	p.circuitOpenAt = time.Time{}
	p.halfOpenProbe = false
	p.state = StateReady
	p.lastError = ""
	p.stateMu.Unlock()
}

func (p *CloudflareProvider) recordFailure(cfg CloudflareConfig, st ProviderState, errMsg string, tripBreaker bool) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	p.state = st
	p.lastError = p.redact(errMsg)
	if tripBreaker {
		p.consecFailures++
		p.halfOpenProbe = false
		if p.consecFailures >= cfg.BreakerMaxFail && p.circuitOpenAt.IsZero() {
			p.circuitOpenAt = time.Now()
		}
	}
}

type systemOneRequest struct {
	Model     string                       `json:"model"`
	State     any                          `json:"state"`
	Questions map[string]systemOneQuestion `json:"questions"`
}

type systemOneQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type cloudflareEnvelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Messages []any `json:"messages"`
}

type systemOneResponse struct {
	Model   string                     `json:"model"`
	Answers map[string]json.RawMessage `json:"answers"`
	Usage   *struct {
		Neurons          *float64 `json:"neurons,omitempty"`
		PromptTokens     int      `json:"prompt_tokens,omitempty"`
		CompletionTokens int      `json:"completion_tokens,omitempty"`
	} `json:"usage,omitempty"`
}

type systemOneAnswer struct {
	Type          string          `json:"type"`
	Noul          *float64        `json:"noul,omitempty"`
	Yes           *float64        `json:"yes,omitempty"`
	Choice        string          `json:"choice,omitempty"`
	Selected      string          `json:"selected,omitempty"`
	Score         *float64        `json:"score,omitempty"`
	Confidence    *float64        `json:"confidence,omitempty"`
	Probabilities json.RawMessage `json:"probabilities,omitempty"`
}

// Decide evaluates requests via Cloudflare Workers AI System One API, batching requests that share the same State.
func (p *CloudflareProvider) Decide(ctx context.Context, reqs []Request) ([]Decision, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	p.mu.RLock()
	closed := p.closed
	cfg := p.cfg
	client := p.client
	sem := p.sem
	budget := p.budget
	p.mu.RUnlock()

	if closed {
		return nil, errors.New("cloudflare provider closed")
	}
	if !cfg.Enabled {
		p.recordFailure(cfg, StateDisabled, "cloudflare decision provider is disabled", false)
		return nil, errors.New("cloudflare decision provider disabled")
	}
	if strings.TrimSpace(cfg.AccountID) == "" || strings.TrimSpace(cfg.APIToken) == "" {
		p.recordFailure(cfg, StateNotConfigured, "cloudflare account_id or api_token is not configured", false)
		return nil, errors.New("cloudflare decision provider not configured")
	}
	tariff, ok := p.lookupTariffLocked(cfg)
	if !ok {
		err := fmt.Errorf("%w: %s", ErrUnknownModelTariff, cfg.ModelID)
		p.recordFailure(cfg, StateModelUnavailable, err.Error(), false)
		return nil, err
	}
	if err := p.allowCircuit(cfg); err != nil {
		return nil, err
	}

	// Group requests by shared State so a single API call evaluates all questions for that context.
	type batchGroup struct {
		state   string
		indices []int
	}
	var groups []batchGroup
	groupIdx := make(map[string]int)
	for i, req := range reqs {
		if idx, exists := groupIdx[req.State]; exists {
			groups[idx].indices = append(groups[idx].indices, i)
		} else {
			groupIdx[req.State] = len(groups)
			groups = append(groups, batchGroup{state: req.State, indices: []int{i}})
		}
	}

	results := make([]Decision, len(reqs))
	maxQ := cfg.MaxQuestions
	if maxQ <= 0 || maxQ > DefaultCloudflareMaxQuestions {
		maxQ = DefaultCloudflareMaxQuestions
	}
	for _, grp := range groups {
		for startIdx := 0; startIdx < len(grp.indices); startIdx += maxQ {
			endIdx := startIdx + maxQ
			if endIdx > len(grp.indices) {
				endIdx = len(grp.indices)
			}
			chunk := grp.indices[startIdx:endIdx]
			subReqs := make([]Request, len(chunk))
			for j, origIdx := range chunk {
				subReqs[j] = reqs[origIdx]
			}
			subDecs, err := p.decideBatch(ctx, cfg, client, sem, budget, tariff, grp.state, subReqs)
			if err != nil {
				return nil, err
			}
			for j, origIdx := range chunk {
				results[origIdx] = subDecs[j]
			}
		}
	}
	return results, nil
}

func formatSystemOneState(rawState string, contextWindow int, numQuestions int) any {
	trimmed := strings.TrimSpace(rawState)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	if contextWindow <= 0 {
		contextWindow = DefaultCloudflareContextWindow
	}
	// Reserve ~120 tokens per question + 512 base tokens so AKES compacts long text explicitly
	// instead of relying on silent Cloudflare truncation.
	reservedTokens := 512 + numQuestions*120
	availTokens := contextWindow - reservedTokens
	if availTokens < 256 {
		availTokens = 256
	}
	maxChars := availTokens * 3
	if len(rawState) <= maxChars {
		return rawState
	}
	head := maxChars * 2 / 3
	tail := maxChars - head - 40
	if tail < 64 {
		return rawState[:maxChars]
	}
	return rawState[:head] + "\n[...compacted by AKES...]\n" + rawState[len(rawState)-tail:]
}

func (p *CloudflareProvider) decideBatch(
	ctx context.Context,
	cfg CloudflareConfig,
	client *http.Client,
	sem chan struct{},
	budget *BudgetTracker,
	tariff CloudflareTariff,
	sharedState string,
	reqs []Request,
) ([]Decision, error) {
	questions := make(map[string]systemOneQuestion, len(reqs))
	qIDs := make([]string, len(reqs))
	for i, req := range reqs {
		qid := fmt.Sprintf("q%d", i)
		qIDs[i] = qid
		questions[qid] = buildSystemOneQuestion(req)
	}

	selector := strings.TrimSpace(cfg.ModelSelector)
	if selector == "" {
		selector = strings.TrimPrefix(cfg.ModelID, "@cf/cloudflare/")
	}
	payload := systemOneRequest{
		Model:     selector,
		State:     formatSystemOneState(sharedState, cfg.ContextWindow, len(reqs)),
		Questions: questions,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal cloudflare decision request: %w", err)
	}

	// Conservative input token estimate (~3 chars per token + 32 overhead tokens).
	estInputTokens := len(bodyBytes)/3 + 32
	estNeurons, err := tariff.EstimateNeurons(estInputTokens, 0)
	if err != nil {
		p.recordFailure(cfg, StateModelUnavailable, err.Error(), false)
		return nil, err
	}

	var reservation BudgetReservation
	if budget != nil {
		reservation, err = budget.Reserve(ctx, cfg.AccountID, estNeurons, cfg.BudgetPolicy)
		if err != nil {
			if errors.Is(err, ErrDailyBudgetReached) {
				p.recordFailure(cfg, StateDailyBudgetReached, err.Error(), false)
			}
			return nil, err
		}
	}

	// Acquire concurrency slot respecting context cancellation.
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		if budget != nil {
			_ = budget.Release(context.Background(), reservation)
		}
		p.recordFailure(cfg, StateTimeout, ctx.Err().Error(), true)
		return nil, ctx.Err()
	}

	endpoint := fmt.Sprintf("%s/accounts/%s/ai/run/%s", cfg.BaseURL, url.PathEscape(cfg.AccountID), escapeModelPath(cfg.ModelID))
	start := time.Now()
	respBody, respHeader, statusCode, callErr := p.doWithSingleRetry(ctx, cfg, client, endpoint, bodyBytes)
	if callErr != nil {
		if budget != nil {
			_ = budget.Release(context.Background(), reservation)
		}
		st, trip := classifyCloudflareError(statusCode, respBody, callErr)
		p.recordFailure(cfg, st, callErr.Error(), trip)
		return nil, errors.New(p.redact(callErr.Error()))
	}

	parsed, actualNeurons, parseErr := parseAndValidateSystemOneResponse(respBody, respHeader, reqs, qIDs, cfg.ModelID, tariff)
	if parseErr != nil {
		if budget != nil {
			// Request reached Cloudflare and succeeded HTTP 200, so commit estimated usage.
			_ = budget.Commit(context.Background(), reservation, actualNeurons)
		}
		p.recordFailure(cfg, StateInvalidResponse, parseErr.Error(), false)
		return nil, parseErr
	}

	if budget != nil {
		_ = budget.Commit(context.Background(), reservation, actualNeurons)
	}
	p.recordSuccess()

	elapsed := time.Since(start)
	for i := range parsed {
		parsed[i].Duration = elapsed
	}
	return parsed, nil
}

func (p *CloudflareProvider) doWithSingleRetry(
	ctx context.Context,
	cfg CloudflareConfig,
	client *http.Client,
	endpoint string,
	bodyBytes []byte,
) ([]byte, http.Header, int, error) {
	var lastErr error
	var lastBody []byte
	var lastHdr http.Header
	var lastStatus int

	for attempt := 0; attempt < 2; attempt++ {
		reqCtx := ctx
		var cancel context.CancelFunc
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			reqCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		} else {
			// Bound single attempt by cfg.Timeout if parent deadline is longer.
			reqCtx, cancel = context.WithTimeout(ctx, cfg.Timeout)
		}

		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			cancel()
			return nil, nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			lastStatus = 0
			if attempt == 0 && isTransientNetErr(ctx, err) && hasRetryBudget(ctx, 250*time.Millisecond) {
				if sleepWithContext(ctx, 200*time.Millisecond) {
					continue
				}
			}
			return nil, nil, 0, lastErr
		}

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		cancel()

		lastBody = raw
		lastHdr = resp.Header
		lastStatus = resp.StatusCode

		if readErr != nil {
			lastErr = readErr
			if attempt == 0 && hasRetryBudget(ctx, 250*time.Millisecond) && sleepWithContext(ctx, 200*time.Millisecond) {
				continue
			}
			return lastBody, lastHdr, lastStatus, lastErr
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return raw, resp.Header, resp.StatusCode, nil
		}

		lastErr = fmt.Errorf("cloudflare HTTP %d: %s", resp.StatusCode, extractCloudflareErrorSummary(raw))
		if !isRetryableStatus(resp.StatusCode, raw) || attempt > 0 {
			return lastBody, lastHdr, lastStatus, lastErr
		}

		wait := parseRetryAfter(resp.Header.Get("Retry-After"))
		if wait <= 0 {
			wait = 250 * time.Millisecond
		}
		if wait > 2*time.Second || !hasRetryBudget(ctx, wait+200*time.Millisecond) {
			return lastBody, lastHdr, lastStatus, lastErr
		}
		if !sleepWithContext(ctx, wait) {
			return lastBody, lastHdr, lastStatus, ctx.Err()
		}
	}
	return lastBody, lastHdr, lastStatus, lastErr
}

func buildSystemOneQuestion(req Request) systemOneQuestion {
	switch req.Operation {
	case Verify:
		return systemOneQuestion{
			Type:         "noul",
			Instructions: req.Question,
		}
	case Evaluate:
		criteria := make([]string, len(req.Candidates))
		for i, c := range req.Candidates {
			criteria[i] = c.Description
		}
		return systemOneQuestion{
			Type:         "score",
			Instructions: req.Question,
			Criteria:     criteria,
		}
	default: // Classify, Choose
		criteria := make(map[string]string, len(req.Candidates))
		for _, c := range req.Candidates {
			criteria[c.ID] = c.Description
		}
		return systemOneQuestion{
			Type:         "choice",
			Instructions: req.Question,
			Criteria:     criteria,
		}
	}
}

func parseAndValidateSystemOneResponse(
	raw []byte,
	hdr http.Header,
	reqs []Request,
	qIDs []string,
	modelID string,
	tariff CloudflareTariff,
) ([]Decision, *float64, error) {
	var env cloudflareEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, fmt.Errorf("invalid cloudflare JSON response: %w", err)
	}

	var sysResp systemOneResponse
	if len(env.Result) > 0 && string(env.Result) != "null" {
		if !env.Success && len(env.Errors) > 0 {
			return nil, nil, fmt.Errorf("cloudflare API error: %s", env.Errors[0].Message)
		}
		if err := json.Unmarshal(env.Result, &sysResp); err != nil {
			return nil, nil, fmt.Errorf("invalid cloudflare result payload: %w", err)
		}
	} else {
		if len(env.Errors) > 0 {
			return nil, nil, fmt.Errorf("cloudflare API error: %s", env.Errors[0].Message)
		}
		if err := json.Unmarshal(raw, &sysResp); err != nil {
			return nil, nil, fmt.Errorf("invalid system one payload: %w", err)
		}
	}

	if len(sysResp.Answers) == 0 {
		return nil, nil, errors.New("cloudflare response missing answers")
	}

	var actualNeurons *float64
	if hdr != nil {
		if v := strings.TrimSpace(hdr.Get("X-Cloudflare-Neurons")); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
				actualNeurons = &f
			}
		}
	}
	if actualNeurons == nil && sysResp.Usage != nil {
		if sysResp.Usage.Neurons != nil && *sysResp.Usage.Neurons >= 0 {
			v := *sysResp.Usage.Neurons
			actualNeurons = &v
		} else if sysResp.Usage.PromptTokens > 0 {
			if est, err := tariff.EstimateNeurons(sysResp.Usage.PromptTokens, sysResp.Usage.CompletionTokens); err == nil {
				actualNeurons = &est
			}
		}
	}

	out := make([]Decision, len(reqs))
	respModel := strings.TrimSpace(sysResp.Model)
	if respModel == "" {
		respModel = modelID
	}

	for i, req := range reqs {
		qid := qIDs[i]
		ansRaw, ok := sysResp.Answers[qid]
		if !ok {
			return nil, actualNeurons, fmt.Errorf("cloudflare response missing answer for question %q", qid)
		}
		var ans systemOneAnswer
		if err := json.Unmarshal(ansRaw, &ans); err != nil {
			return nil, actualNeurons, fmt.Errorf("invalid answer payload for %q: %w", qid, err)
		}
		dec, err := mapSystemOneAnswer(req, ans, respModel)
		if err != nil {
			return nil, actualNeurons, fmt.Errorf("invalid answer for %q: %w", qid, err)
		}
		out[i] = dec
	}
	return out, actualNeurons, nil
}

func mapSystemOneAnswer(req Request, ans systemOneAnswer, modelID string) (Decision, error) {
	dec := Decision{
		ID:           newDecisionID(),
		ModelID:      modelID,
		ModelVersion: "cloudflare",
		Status:       "ok",
	}
	allowed := make(map[string]bool, len(req.Candidates))
	for _, c := range req.Candidates {
		allowed[c.ID] = true
	}

	switch req.Operation {
	case Verify:
		valPtr := ans.Noul
		if valPtr == nil {
			valPtr = ans.Yes
		}
		if valPtr == nil {
			return dec, errors.New("noul answer missing probability")
		}
		p := *valPtr
		if !validProb(p) {
			return dec, fmt.Errorf("noul probability out of range: %v", p)
		}
		if p >= 0.5 {
			dec.Choice = "true"
			dec.Confidence = p
		} else {
			dec.Choice = "false"
			dec.Confidence = 1 - p
		}
		if !allowed[dec.Choice] {
			return dec, fmt.Errorf("verify candidate %q not in allowed candidates", dec.Choice)
		}
		dec.Scores = map[string]float64{"true": p, "false": 1 - p}
		return dec, nil

	case Evaluate:
		var probs []float64
		if err := json.Unmarshal(ans.Probabilities, &probs); err != nil {
			return dec, fmt.Errorf("score probabilities must be an array: %w", err)
		}
		if len(probs) != len(req.Candidates) {
			return dec, fmt.Errorf("score probabilities length %d does not match %d candidates", len(probs), len(req.Candidates))
		}
		scores := make(map[string]float64, len(probs))
		sum := 0.0
		bestIdx := 0
		bestProb := -1.0
		for i, p := range probs {
			if !validProb(p) {
				return dec, fmt.Errorf("score probability out of range at index %d: %v", i, p)
			}
			sum += p
			scores[req.Candidates[i].ID] = p
			if p > bestProb {
				bestProb = p
				bestIdx = i
			}
		}
		if sum < 0.90 || sum > 1.10 {
			return dec, fmt.Errorf("score probabilities sum %v out of bounds", sum)
		}
		dec.Choice = req.Candidates[bestIdx].ID
		dec.Scores = scores
		if ans.Confidence != nil {
			if !validProb(*ans.Confidence) {
				return dec, fmt.Errorf("confidence out of range: %v", *ans.Confidence)
			}
			dec.Confidence = *ans.Confidence
		} else {
			dec.Confidence = bestProb
		}
		return dec, nil

	default: // Classify, Choose
		choice := strings.TrimSpace(ans.Choice)
		if choice == "" {
			choice = strings.TrimSpace(ans.Selected)
		}
		if !allowed[choice] {
			return dec, fmt.Errorf("choice %q is not in allowed candidates", choice)
		}
		var probs map[string]float64
		if len(ans.Probabilities) > 0 && string(ans.Probabilities) != "null" {
			if err := json.Unmarshal(ans.Probabilities, &probs); err != nil {
				return dec, fmt.Errorf("choice probabilities must be an object: %w", err)
			}
			sum := 0.0
			for k, p := range probs {
				if !allowed[k] {
					return dec, fmt.Errorf("unexpected candidate %q in probabilities", k)
				}
				if !validProb(p) {
					return dec, fmt.Errorf("probability for %q out of range: %v", k, p)
				}
				sum += p
			}
			if len(probs) > 0 && (sum < 0.90 || sum > 1.10) {
				return dec, fmt.Errorf("choice probabilities sum %v out of bounds", sum)
			}
		}
		conf := 0.0
		if ans.Confidence != nil {
			if !validProb(*ans.Confidence) {
				return dec, fmt.Errorf("confidence out of range: %v", *ans.Confidence)
			}
			conf = *ans.Confidence
		} else if p, ok := probs[choice]; ok {
			conf = p
		} else {
			return dec, errors.New("choice answer missing confidence and probabilities")
		}
		dec.Choice = choice
		dec.Confidence = conf
		dec.Scores = probs
		return dec, nil
	}
}

func validProb(p float64) bool {
	return !math.IsNaN(p) && !math.IsInf(p, 0) && p >= 0 && p <= 1
}

// TestConnection verifies credentials, connectivity, and model compatibility with a lightweight System One probe.
func (p *CloudflareProvider) TestConnection(ctx context.Context, overrideModelID string) (time.Duration, error) {
	p.mu.RLock()
	cfg := p.cfg
	client := p.client
	p.mu.RUnlock()

	if strings.TrimSpace(cfg.AccountID) == "" || strings.TrimSpace(cfg.APIToken) == "" {
		p.recordFailure(cfg, StateNotConfigured, "cloudflare account_id or api_token is not configured", false)
		return 0, errors.New("cloudflare account_id and api_token are required")
	}
	modelID := strings.TrimSpace(overrideModelID)
	if modelID == "" {
		modelID = cfg.ModelID
	}
	if modelID == "" {
		modelID = DefaultCloudflareModelID
	}

	probe := systemOneRequest{
		Model: strings.TrimPrefix(modelID, "@cf/cloudflare/"),
		State: "Connectivity check.",
		Questions: map[string]systemOneQuestion{
			"ok": {Type: "noul", Instructions: "Is this a valid connectivity check?"},
		},
	}
	if sel := strings.TrimSpace(cfg.ModelSelector); sel != "" && modelID == cfg.ModelID {
		probe.Model = sel
	}
	bodyBytes, _ := json.Marshal(probe)
	endpoint := fmt.Sprintf("%s/accounts/%s/ai/run/%s", cfg.BaseURL, url.PathEscape(cfg.AccountID), escapeModelPath(modelID))

	tariff, hasTariff := cfg.Tariffs[modelID]
	var reservation BudgetReservation
	hasReservation := false
	if p.budget != nil && strings.TrimSpace(cfg.AccountID) != "" {
		estNeurons := 0.05
		if hasTariff && tariff.Known {
			if n, err := tariff.EstimateNeurons(len(bodyBytes)/3+16, 0); err == nil {
				estNeurons = n
			}
		}
		res, rErr := p.budget.Reserve(ctx, cfg.AccountID, estNeurons, cfg.BudgetPolicy)
		if rErr != nil {
			if errors.Is(rErr, ErrDailyBudgetReached) {
				p.recordFailure(cfg, StateDailyBudgetReached, rErr.Error(), false)
			}
			return 0, rErr
		}
		reservation = res
		hasReservation = true
	}

	probeCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		if hasReservation {
			_ = p.budget.Release(context.Background(), reservation)
		}
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")

	start := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(start)
	if err != nil {
		if hasReservation {
			_ = p.budget.Release(context.Background(), reservation)
		}
		st, _ := classifyCloudflareError(0, nil, err)
		p.recordFailure(cfg, st, err.Error(), false)
		return latency, errors.New(p.redact(err.Error()))
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if hasReservation {
			_ = p.budget.Release(context.Background(), reservation)
		}
		apiErr := fmt.Errorf("cloudflare HTTP %d: %s", resp.StatusCode, extractCloudflareErrorSummary(raw))
		st, _ := classifyCloudflareError(resp.StatusCode, raw, apiErr)
		p.recordFailure(cfg, st, apiErr.Error(), false)
		return latency, errors.New(p.redact(apiErr.Error()))
	}

	dummyReq := []Request{{
		Profile: "probe", ProfileVersion: 1, Operation: Verify, Question: "ok", State: "Connectivity check.",
		Candidates: []Candidate{{ID: "false", Description: "no"}, {ID: "true", Description: "yes"}},
	}}
	_, actualNeurons, parseErr := parseAndValidateSystemOneResponse(raw, resp.Header, dummyReq, []string{"ok"}, modelID, tariff)
	if hasReservation {
		_ = p.budget.Commit(context.Background(), reservation, actualNeurons)
	}
	if parseErr != nil {
		p.recordFailure(cfg, StateInvalidResponse, parseErr.Error(), false)
		return latency, parseErr
	}
	if modelID == cfg.ModelID && cfg.Enabled {
		if _, ok := p.lookupTariffLocked(cfg); ok {
			p.recordSuccess()
		}
	}
	return latency, nil
}

// RefreshCatalog queries Cloudflare Workers AI models/search for Clef-compatible models without changing active model.
func (p *CloudflareProvider) RefreshCatalog(ctx context.Context) ([]CloudflareCatalogEntry, error) {
	p.mu.RLock()
	cfg := p.cfg
	client := p.client
	p.mu.RUnlock()

	if strings.TrimSpace(cfg.AccountID) == "" || strings.TrimSpace(cfg.APIToken) == "" {
		return nil, errors.New("cloudflare account_id and api_token are required to refresh catalog")
	}

	endpoint := fmt.Sprintf("%s/accounts/%s/ai/models/search?search=clef", cfg.BaseURL, url.PathEscape(cfg.AccountID))
	reqCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)

	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New(p.redact(err.Error()))
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cloudflare catalog HTTP %d: %s", resp.StatusCode, p.redact(extractCloudflareErrorSummary(raw)))
	}

	var out struct {
		Success bool `json:"success"`
		Result  []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("invalid cloudflare catalog response: %w", err)
	}

	entries := make([]CloudflareCatalogEntry, 0, len(out.Result))
	for _, item := range out.Result {
		id := strings.TrimSpace(item.Name)
		if id == "" {
			continue
		}
		_, known := cfg.Tariffs[id]
		if known {
			known = cfg.Tariffs[id].Known
		}
		entries = append(entries, CloudflareCatalogEntry{
			ID:          id,
			Name:        id,
			Recommended: id == DefaultCloudflareModelID,
			Description: strings.TrimSpace(item.Description),
			Source:      "api",
			TariffKnown: known,
		})
	}
	return entries, nil
}

func escapeModelPath(modelID string) string {
	parts := strings.Split(strings.TrimPrefix(modelID, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func classifyCloudflareError(status int, body []byte, err error) (ProviderState, bool) {
	if errors.Is(err, context.DeadlineExceeded) {
		return StateTimeout, true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return StateTimeout, true
	}
	lower := strings.ToLower(string(body) + " " + err.Error())
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		if strings.Contains(lower, "quota") || strings.Contains(lower, "neuron") {
			return StateProviderQuotaExceeded, false
		}
		return StateAuthFailed, false
	case http.StatusNotFound:
		return StateModelUnavailable, false
	case http.StatusPaymentRequired:
		return StateProviderQuotaExceeded, false
	case http.StatusTooManyRequests:
		if strings.Contains(lower, "quota") || strings.Contains(lower, "daily") || strings.Contains(lower, "neuron") {
			return StateProviderQuotaExceeded, false
		}
		return StateRateLimited, true
	default:
		if status >= 500 || status == 0 {
			return StateTemporarilyUnavailable, true
		}
		return StateInvalidResponse, false
	}
}

func isRetryableStatus(status int, body []byte) bool {
	if status >= 500 {
		return true
	}
	if status == http.StatusTooManyRequests {
		lower := strings.ToLower(string(body))
		if strings.Contains(lower, "quota") || strings.Contains(lower, "daily") {
			return false
		}
		return true
	}
	return false
}

func isTransientNetErr(parentCtx context.Context, err error) bool {
	if parentCtx.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	return true
}

func hasRetryBudget(ctx context.Context, needed time.Duration) bool {
	dl, ok := ctx.Deadline()
	if !ok {
		return true
	}
	return time.Until(dl) > needed
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(val); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func extractCloudflareErrorSummary(raw []byte) string {
	var env cloudflareEnvelope
	if json.Unmarshal(raw, &env) == nil && len(env.Errors) > 0 {
		return env.Errors[0].Message
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	if s == "" {
		return "empty error response"
	}
	return s
}
