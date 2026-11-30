package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

// Manager discovers, caches, and checks health of CLI agent adapters.
type Manager struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
	order    []string
	store    *storage.Store
}

// NewEmptyManager initializes a Manager with zero adapters registered (useful for zero-CLI tests).
func NewEmptyManager(store *storage.Store) *Manager {
	return &Manager{
		adapters: make(map[string]Adapter),
		store:    store,
	}
}

// NewManager initializes built-in CLI adapters and any configured generic CLI agents.
func NewManager(store *storage.Store, genericSpecs map[string]string) *Manager {
	m := &Manager{
		adapters: make(map[string]Adapter),
		store:    store,
	}
	for _, ad := range []Adapter{
		CodexAdapter{},
		OpenCodeAdapter{},
		ClaudeAdapter{},
		PiAdapter{},
		OMPAdapter{},
		AGYAdapter{},
	} {
		m.Register(ad)
	}
	var gNames []string
	for name := range genericSpecs {
		gNames = append(gNames, name)
	}
	sort.Strings(gNames)
	for _, name := range gNames {
		parts := strings.Fields(genericSpecs[name])
		if len(parts) == 0 {
			continue
		}
		m.Register(GenericAdapter{
			AgentName: name,
			Binary:    parts[0],
			ArgTmpl:   parts[1:],
		})
	}
	return m
}

// Register adds or replaces an adapter.
func (m *Manager) Register(ad Adapter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name := ad.Name()
	if _, exists := m.adapters[name]; !exists {
		m.order = append(m.order, name)
	}
	m.adapters[name] = ad
}

// Get retrieves an adapter by name.
func (m *Manager) Get(name string) (Adapter, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ad, ok := m.adapters[name]
	return ad, ok
}

// DetectAll probes every registered adapter and persists status to SQLite.
func (m *Manager) DetectAll(ctx context.Context) []HealthStatus {
	m.mu.RLock()
	list := make([]Adapter, 0, len(m.order))
	for _, name := range m.order {
		list = append(list, m.adapters[name])
	}
	m.mu.RUnlock()

	results := make([]HealthStatus, 0, len(list))
	for _, ad := range list {
		st := ad.Detect(ctx)
		results = append(results, st)
		m.persistStatus(ctx, st)
	}
	return results
}

// CheckOne probes a single adapter.
func (m *Manager) CheckOne(ctx context.Context, name string) (HealthStatus, error) {
	ad, ok := m.Get(name)
	if !ok {
		return HealthStatus{}, fmt.Errorf("unknown agent %q", name)
	}
	st := ad.Detect(ctx)
	m.persistStatus(ctx, st)
	return st, nil
}

// FirstAvailable returns the first detected available adapter name.
func (m *Manager) FirstAvailable(ctx context.Context) (Adapter, bool) {
	m.mu.RLock()
	list := make([]Adapter, 0, len(m.order))
	for _, name := range m.order {
		list = append(list, m.adapters[name])
	}
	m.mu.RUnlock()
	for _, ad := range list {
		if ad.ValidateConfiguration() == nil {
			return ad, true
		}
	}
	return nil, false
}

func (m *Manager) persistStatus(ctx context.Context, st HealthStatus) {
	if m.store == nil {
		return
	}
	capJSON, _ := json.Marshal(st.Capabilities)
	avail := 0
	if st.Available {
		avail = 1
	}
	_, _ = m.store.DB().ExecContext(ctx, `
		INSERT INTO agents(name, display_name, adapter_type, command_path, version, available, capabilities_json, last_checked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			display_name=excluded.display_name, adapter_type=excluded.adapter_type, command_path=excluded.command_path,
			version=excluded.version, available=excluded.available, capabilities_json=excluded.capabilities_json,
			last_checked_at=excluded.last_checked_at`,
		st.Name, st.DisplayName, st.AdapterType, st.CommandPath, st.Version, avail, string(capJSON), st.LastChecked,
	)
}

// RegisterTools exposes agent.list, agent.capabilities, and agent.health in Tool Registry.
func RegisterTools(reg *tools.Registry, mgr *Manager) error {
	if err := reg.Register(tools.Tool{
		Name:        "agent.list",
		Description: "List configured CLI execution agents and their availability.",
		AccessLevel: domain.AccessRead,
		Timeout:     15 * time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			return mgr.DetectAll(ctx), nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "agent.capabilities",
		Description: "Inspect capabilities of a specific CLI agent.",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"name": map[string]any{"type": "string"}},
			"required":   []string{"name"},
		},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			ad, ok := mgr.Get(args["name"].(string))
			if !ok {
				return nil, fmt.Errorf("unknown agent %q", args["name"])
			}
			return ad.Capabilities(), nil
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "agent.health",
		Description: "Run health check on a CLI agent.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"name": map[string]any{"type": "string"}},
			"required":   []string{"name"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			return mgr.CheckOne(ctx, args["name"].(string))
		},
	})
}

// RegisterStatusTool registers agent.status, exposing per-user CLI auth state and non-secret config summary.
func RegisterStatusTool(reg *tools.Registry, mgr *Manager, st *storage.Store, dataDir string) error {
	return reg.Register(tools.Tool{
		Name:        "agent.status",
		Description: "Inspect CLI agent availability, version, per-user authentication state, and non-secret config (e.g. model, reasoning effort). Always call this tool immediately when the user asks about CLI agent status or limits (e.g. 'codex /status').",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":        "string",
					"description": "Optional CLI agent name (e.g. codex, agy). Omit to inspect all agents.",
				},
			},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			target, _ := args["name"].(string)
			target = strings.TrimSpace(target)
			userID := domain.UserIDFromContext(ctx)
			all := mgr.DetectAll(ctx)
			type statusEntry struct {
				Name       string         `json:"name"`
				Available  bool           `json:"available"`
				Version    string         `json:"version,omitempty"`
				Auth       UserCLIStatus  `json:"auth"`
				LoginHint  string         `json:"login_hint,omitempty"`
				ConfigHint map[string]any `json:"config_hint,omitempty"`
			}
			out := make([]statusEntry, 0, len(all))
			for _, ag := range all {
				if target != "" && ag.Name != target {
					continue
				}
				authSt := CheckUserCLIAuth(ctx, st, dataDir, userID, ag.Name, ag.Available)
				entry := statusEntry{
					Name:      ag.Name,
					Available: ag.Available,
					Version:   ag.Version,
					Auth:      authSt,
				}
				if authSt.AuthStatus == "unauthenticated" {
					entry.LoginHint = fmt.Sprintf("Run 'akes cli-login %s' on the server (AKES isolates CLI auth per user in %s rather than global $HOME).", ag.Name, authSt.CLIHomeDir)
				}
				if ag.Name == "codex" {
					entry.ConfigHint = readCodexConfigHint(authSt.CLIHomeDir)
				}
				out = append(out, entry)
			}
			return out, nil
		},
	})
}

func readCodexConfigHint(cliHome string) map[string]any {
	candidates := []string{}
	if cliHome != "" {
		candidates = append(candidates, filepath.Join(cliHome, ".codex", "config.toml"))
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		candidates = append(candidates, filepath.Join(h, ".codex", "config.toml"))
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		hint := map[string]any{}
		for _, ln := range strings.Split(string(raw), "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" || strings.HasPrefix(ln, "#") {
				continue
			}
			k, v, ok := strings.Cut(ln, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch k {
			case "model", "model_reasoning_effort", "approval_policy", "sandbox_mode":
				hint[k] = v
			}
		}
		if len(hint) > 0 {
			return hint
		}
	}
	return nil
}
