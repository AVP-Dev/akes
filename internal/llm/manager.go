package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/security"
)

// RoleTarget identifies the user/project/conversation/task scope for resolving a personal provider.
type RoleTarget struct {
	Role           string // "conversation", "supervisor", "writer", "critic", "memory", "vision", "asr", "text_norm"
	ProjectID      string
	ConversationID string
	TaskID         string
}

// ResolvedProvider is an immutable runtime snapshot of a resolved provider + connection metadata.
type ResolvedProvider struct {
	Provider       Provider
	ConnectionID   string
	ProviderPreset string
	ModelID        string
	IsPaid         bool
	CostStatus     string // "provider_reported", "estimated", "unknown"
}

// UsageRecord captures telemetry for a single completed or failed LLM request.
type UsageRecord struct {
	UserID            string
	ConnectionID      string
	ProviderPreset    string
	ModelID           string
	RoleName          string
	ProjectID         string
	TaskID            string
	InputTokens       int
	OutputTokens      int
	CachedTokens      int
	ReasoningTokens   int
	LatencyMS         int64
	RequestCount      int
	WaitMS            int64
	RetryAfterSeconds int
	RetryReservations []string
	CostStatus        string
	ErrorCode         string
	RateLimited       bool
}

// UsageHook enforces per-user budgets before LLM calls and records actual usage after.
type UsageHook interface {
	CheckAndReserve(ctx context.Context, connectionID, costStatus string, estTokens int, estCostUSD float64) (reservationID string, allowed bool, reason string, err error)
	RecordAndRelease(ctx context.Context, reservationID string, rec UsageRecord)
}

// RoleResolver resolves a user's personal provider connection for a given RoleTarget.
type RoleResolver func(ctx context.Context, target RoleTarget) (ResolvedProvider, error)

// FallbackResolver resolves ordered secondary providers for a given RoleTarget and primary provider.
type FallbackResolver func(ctx context.Context, target RoleTarget, primary ResolvedProvider) []ResolvedProvider

// Manager holds configured chat, vision, and memory LLM providers, and optionally delegates
// per-user resolution to a RoleResolver.
type Manager struct {
	mu                    sync.RWMutex
	chat                  Provider
	vision                Provider
	memory                Provider
	allowPaidAutoFallback bool
	redactor              *security.Redactor
	roleResolver          RoleResolver
	fallbackResolver      FallbackResolver
	usageHook             UsageHook
}

// NewManager builds providers from config.LLMConfig.
func NewManager(cfg config.LLMConfig, redactor *security.Redactor) *Manager {
	m := &Manager{
		allowPaidAutoFallback: cfg.AllowPaidAutoFallback,
		redactor:              redactor,
	}
	m.Reload(cfg)
	return m
}

// Reload updates provider instances from updated config.
func (m *Manager) Reload(cfg config.LLMConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.allowPaidAutoFallback = cfg.AllowPaidAutoFallback
	m.chat = NewOpenAIClient(cfg.Chat, m.redactor)
	if cfg.Vision != nil && cfg.Vision.ModelID != "" {
		m.vision = NewOpenAIClient(*cfg.Vision, m.redactor)
	} else {
		m.vision = nil
	}
	if cfg.Memory != nil && cfg.Memory.ModelID != "" {
		m.memory = NewOpenAIClient(*cfg.Memory, m.redactor)
	} else {
		m.memory = nil
	}
}

// SetProviders injects custom/mock providers (useful for tests).
func (m *Manager) SetProviders(chat, vision, memory Provider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chat = chat
	m.vision = vision
	m.memory = memory
}

// SetRoleResolver registers a per-user RoleResolver (used in multi-user runtime).
func (m *Manager) SetRoleResolver(fn RoleResolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.roleResolver = fn
}

// SetFallbackResolver registers an optional per-user fallback resolver.
func (m *Manager) SetFallbackResolver(fn FallbackResolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fallbackResolver = fn
}

// SetUsageHook registers a budget enforcement and usage recording hook.
func (m *Manager) SetUsageHook(h UsageHook) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usageHook = h
}

// ResolveForRole resolves the active provider for ctx and target.
// When a RoleResolver is registered and ctx carries an authenticated user_id,
// it resolves strictly from that user's personal connections without falling back to global config.
func (m *Manager) ResolveForRole(ctx context.Context, target RoleTarget) (ResolvedProvider, error) {
	m.mu.RLock()
	resolver := m.roleResolver
	fbResolver := m.fallbackResolver
	allowPaid := m.allowPaidAutoFallback
	uh := m.usageHook
	m.mu.RUnlock()

	if resolver != nil {
		if domain.UserIDFromContext(ctx) == "" {
			return ResolvedProvider{}, errors.New("authenticated user context required for LLM resolution")
		}
		res, err := resolver(ctx, target)
		if err != nil {
			return res, err
		}
		primary := meter(ctx, res, target, uh)
		if fbResolver != nil {
			fbs := fbResolver(ctx, target, res)
			if len(fbs) > 0 {
				fbProvs := make([]Provider, 0, len(fbs))
				for _, fb := range fbs {
					if fb.Provider != nil {
						fbProvs = append(fbProvs, meter(ctx, fb, target, uh))
					}
				}
				primary = NewFallbackProvider(primary, fbProvs, allowPaid)
			}
		}
		res.Provider = primary
		return res, nil
	}

	switch target.Role {
	case "vision":
		p, err := m.Vision()
		if err != nil {
			return ResolvedProvider{}, err
		}
		return ResolvedProvider{Provider: p, ModelID: p.Profile().ModelID, IsPaid: p.Profile().IsPaid, CostStatus: "unknown"}, nil
	case "memory":
		p := m.Memory()
		if p == nil {
			return ResolvedProvider{}, ErrAPIKeyMissing
		}
		return ResolvedProvider{Provider: p, ModelID: p.Profile().ModelID, IsPaid: p.Profile().IsPaid, CostStatus: "unknown"}, nil
	default:
		p := m.Chat()
		if p == nil {
			return ResolvedProvider{}, ErrAPIKeyMissing
		}
		return ResolvedProvider{Provider: p, ModelID: p.Profile().ModelID, IsPaid: p.Profile().IsPaid, CostStatus: "unknown"}, nil
	}
}

// Chat returns the primary conversation provider.
func (m *Manager) Chat() Provider {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.chat
}

// Vision returns a vision-capable provider if chat or dedicated vision profile supports vision.
func (m *Manager) Vision() (Provider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.chat != nil && m.chat.Profile().SupportsVision {
		return m.chat, nil
	}
	if m.vision != nil && m.vision.Profile().SupportsVision {
		if m.vision.Profile().IsPaid && !m.allowPaidAutoFallback && m.chat != nil && !m.chat.Profile().IsPaid {
			return nil, ErrVisionUnsupported
		}
		return m.vision, nil
	}
	return nil, ErrVisionUnsupported
}

// Memory returns the dedicated memory model provider or falls back to chat.
func (m *Manager) Memory() Provider {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.memory != nil {
		return m.memory
	}
	return m.chat
}

// Meter applies the same budget and usage hook to explicitly assigned providers.
func (m *Manager) Meter(ctx context.Context, res ResolvedProvider, target RoleTarget) Provider {
	m.mu.RLock()
	hook := m.usageHook
	m.mu.RUnlock()
	return meter(ctx, res, target, hook)
}

func meter(ctx context.Context, res ResolvedProvider, target RoleTarget, hook UsageHook) Provider {
	if hook == nil || res.Provider == nil {
		return res.Provider
	}
	return &meteredProvider{inner: res.Provider, meta: res, target: target, userID: domain.UserIDFromContext(ctx), hook: hook}
}

type meteredProvider struct {
	inner  Provider
	meta   ResolvedProvider
	target RoleTarget
	userID string
	hook   UsageHook
}

func (p *meteredProvider) Profile() config.LLMProfile {
	return p.inner.Profile()
}

func (p *meteredProvider) estimateTokens(req ChatRequest) int {
	inChars := 0
	for _, m := range req.Messages {
		inChars += len(m.Content) + 32
		for _, part := range m.Parts {
			inChars += len(part.Text)
			if part.ImageURL != nil {
				inChars += 4096
			}
		}
	}
	inTok := inChars / 4
	if inTok < 8 {
		inTok = 8
	}
	outTok := req.MaxOutputTokens
	if outTok <= 0 {
		outTok = p.inner.Profile().MaxOutputTokens
	}
	if outTok <= 0 {
		outTok = 256
	}
	return inTok + outTok
}

func (p *meteredProvider) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	resID, allowed, reason, err := p.hook.CheckAndReserve(ctx, p.meta.ConnectionID, p.meta.CostStatus, p.estimateTokens(req), 0)
	if err != nil {
		return ChatResponse{}, err
	}
	if !allowed {
		return ChatResponse{}, fmt.Errorf("budget exceeded: %s", reason)
	}
	start := time.Now()
	ctx, attempts := providerhttp.Track(ctx)
	attempts.ReserveRetry = func(ctx context.Context) (string, error) {
		id, allowed, _, err := p.hook.CheckAndReserve(ctx, p.meta.ConnectionID, p.meta.CostStatus, p.estimateTokens(req), 0)
		if !allowed && err == nil {
			err = providerhttp.ErrRetryBudget
		}
		return id, err
	}
	resp, callErr := p.inner.Chat(ctx, req)
	p.record(ctx, resID, time.Since(start), resp.Usage, callErr, attempts)
	return resp, callErr
}

func (p *meteredProvider) Stream(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResponse, error) {
	resID, allowed, reason, err := p.hook.CheckAndReserve(ctx, p.meta.ConnectionID, p.meta.CostStatus, p.estimateTokens(req), 0)
	if err != nil {
		return ChatResponse{}, err
	}
	if !allowed {
		return ChatResponse{}, fmt.Errorf("budget exceeded: %s", reason)
	}
	start := time.Now()
	ctx, attempts := providerhttp.Track(ctx)
	attempts.ReserveRetry = func(ctx context.Context) (string, error) {
		id, allowed, _, err := p.hook.CheckAndReserve(ctx, p.meta.ConnectionID, p.meta.CostStatus, p.estimateTokens(req), 0)
		if !allowed && err == nil {
			err = providerhttp.ErrRetryBudget
		}
		return id, err
	}
	resp, callErr := p.inner.Stream(ctx, req, onDelta)
	p.record(ctx, resID, time.Since(start), resp.Usage, callErr, attempts)
	return resp, callErr
}

func (p *meteredProvider) record(ctx context.Context, resID string, dur time.Duration, u Usage, callErr error, attempts *providerhttp.Attempts) {
	errCode := ""
	rateLimited := false
	if callErr != nil {
		errCode = "llm_error"
		if errors.Is(callErr, ErrRateLimited) || strings.Contains(strings.ToLower(callErr.Error()), "429") {
			errCode = "rate_limited"
			rateLimited = true
		} else if errors.Is(callErr, context.Canceled) {
			errCode = "canceled"
		}
	}
	costStatus := p.meta.CostStatus
	if costStatus == "" {
		costStatus = "unknown"
	}
	p.hook.RecordAndRelease(ctx, resID, UsageRecord{
		UserID:            p.userID,
		ConnectionID:      p.meta.ConnectionID,
		ProviderPreset:    p.meta.ProviderPreset,
		ModelID:           p.meta.ModelID,
		RoleName:          p.target.Role,
		ProjectID:         p.target.ProjectID,
		TaskID:            p.target.TaskID,
		InputTokens:       u.PromptTokens,
		OutputTokens:      u.CompletionTokens,
		CachedTokens:      u.CachedTokens,
		ReasoningTokens:   u.ReasoningTokens,
		LatencyMS:         dur.Milliseconds(),
		RequestCount:      attempts.Count,
		WaitMS:            attempts.Wait.Milliseconds(),
		CostStatus:        costStatus,
		ErrorCode:         errCode,
		RateLimited:       rateLimited || attempts.RateLimited,
		RetryAfterSeconds: int(attempts.RetryAfter.Seconds()),
		RetryReservations: attempts.RetryReservations,
	})
}
