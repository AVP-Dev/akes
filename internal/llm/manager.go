package llm

import (
	"context"
	"sync"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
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

// RoleResolver resolves a user's personal provider connection for a given RoleTarget.
type RoleResolver func(ctx context.Context, target RoleTarget) (ResolvedProvider, error)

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

// ResolveForRole resolves the active provider for ctx and target.
// When a RoleResolver is registered and ctx carries an authenticated user_id,
// it resolves strictly from that user's personal connections without falling back to global config.
func (m *Manager) ResolveForRole(ctx context.Context, target RoleTarget) (ResolvedProvider, error) {
	m.mu.RLock()
	resolver := m.roleResolver
	m.mu.RUnlock()

	if resolver != nil && domain.UserIDFromContext(ctx) != "" {
		return resolver(ctx, target)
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
