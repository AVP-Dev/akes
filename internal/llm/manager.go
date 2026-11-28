package llm

import (
	"sync"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

// Manager holds configured chat, vision, and memory LLM providers.
type Manager struct {
	mu                    sync.RWMutex
	chat                  Provider
	vision                Provider
	memory                Provider
	allowPaidAutoFallback bool
	redactor              *security.Redactor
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
