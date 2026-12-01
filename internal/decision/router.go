package decision

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	ModeLocalOnly  = "local_only"
	ModeCloudOnly  = "cloud_only"
	ModeLocalFirst = "local_first"
	ModeCloudFirst = "cloud_first"

	ProviderKindLocal = "local"
	ProviderKindCloud = "cloud"
	ProviderKindNone  = "none"

	DefaultRouterTotalBudget = 8000 * time.Millisecond
)

var sensitiveStatePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`nvapi-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`sk-(proj|svcacct)-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`(?i)authorization\s*:\s*bearer\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)(?:api[_-]?key|access[_-]?token|auth[_-]?token|secret[_-]?key|password|passwd)\s*[:=]\s*["']?[^\s"']{6,}`),
}

// ContainsSensitiveData reports whether state appears to contain secrets or private credentials
// that must never be sent to an external cloud decision provider.
func ContainsSensitiveData(state string) bool {
	if state == "" {
		return false
	}
	for _, re := range sensitiveStatePatterns {
		if re.MatchString(state) {
			return true
		}
	}
	return false
}

type RouterStatus struct {
	Mode               string            `json:"mode"`
	Primary            string            `json:"primary"`
	Fallback           string            `json:"fallback"`
	LocalAvailable     bool              `json:"local_available"`
	CloudAvailable     bool              `json:"cloud_available"`
	LastFallbackReason string            `json:"last_fallback_reason,omitempty"`
	LastFallbackAt     string            `json:"last_fallback_at,omitempty"`
	Cloud              *CloudflareStatus `json:"cloud,omitempty"`
}

// Router routes decision requests between a local provider and Cloudflare provider
// according to the configured mode, primary/fallback order, total time budget, and
// external-processing security guards.
type Router struct {
	mu          sync.RWMutex
	local       Provider
	cloud       *CloudflareProvider
	mode        string
	primary     string
	fallback    string
	totalBudget time.Duration

	fbMu               sync.Mutex
	lastFallbackReason string
	lastFallbackAt     time.Time
}

func NewRouter(local Provider, cloud *CloudflareProvider, mode, primary, fallback string, totalBudget time.Duration) *Router {
	r := &Router{
		local: local,
		cloud: cloud,
	}
	r.SetPolicy(mode, primary, fallback, totalBudget)
	return r
}

func NormalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeLocalOnly, ModeCloudOnly, ModeLocalFirst, ModeCloudFirst:
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return ModeLocalOnly
	}
}

func (r *Router) SetPolicy(mode, primary, fallback string, totalBudget time.Duration) {
	mode = NormalizeMode(mode)
	switch mode {
	case ModeLocalOnly:
		primary, fallback = ProviderKindLocal, ProviderKindNone
	case ModeCloudOnly:
		primary, fallback = ProviderKindCloud, ProviderKindNone
	case ModeLocalFirst:
		if primary != ProviderKindLocal && primary != ProviderKindCloud {
			primary = ProviderKindLocal
		}
		if fallback != ProviderKindLocal && fallback != ProviderKindCloud && fallback != ProviderKindNone {
			fallback = ProviderKindCloud
		}
	case ModeCloudFirst:
		if primary != ProviderKindLocal && primary != ProviderKindCloud {
			primary = ProviderKindCloud
		}
		if fallback != ProviderKindLocal && fallback != ProviderKindCloud && fallback != ProviderKindNone {
			fallback = ProviderKindLocal
		}
	}
	if totalBudget <= 0 {
		totalBudget = DefaultRouterTotalBudget
	}
	r.mu.Lock()
	r.mode = mode
	r.primary = primary
	r.fallback = fallback
	r.totalBudget = totalBudget
	r.mu.Unlock()
}

func (r *Router) SetLocal(local Provider) Provider {
	r.mu.Lock()
	old := r.local
	r.local = local
	r.mu.Unlock()
	return old
}

func (r *Router) SetCloud(cloud *CloudflareProvider) {
	r.mu.Lock()
	r.cloud = cloud
	r.mu.Unlock()
}

func (r *Router) Capabilities() map[Capability]bool {
	return map[Capability]bool{
		ChoiceCapability: true,
		ScoreCapability:  true,
		NoulCapability:   true,
	}
}

func (r *Router) IsWarm() bool {
	r.mu.RLock()
	mode := r.mode
	primary := r.primary
	local := r.local
	cloud := r.cloud
	r.mu.RUnlock()

	checkLocal := func() bool {
		if local == nil {
			return false
		}
		if w, ok := local.(interface{ IsWarm() bool }); ok {
			return w.IsWarm()
		}
		return true
	}
	checkCloud := func() bool {
		return cloud != nil && cloud.IsWarm()
	}
	switch mode {
	case ModeLocalOnly:
		return checkLocal()
	case ModeCloudOnly:
		return checkCloud()
	default:
		if primary == ProviderKindCloud {
			return checkCloud() || checkLocal()
		}
		return checkLocal() || checkCloud()
	}
}

func (r *Router) Close() error {
	r.mu.Lock()
	local := r.local
	cloud := r.cloud
	r.local = nil
	r.cloud = nil
	r.mu.Unlock()

	var firstErr error
	if c, ok := local.(io.Closer); ok && c != nil {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if cloud != nil {
		if err := cloud.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (r *Router) Status() RouterStatus {
	r.mu.RLock()
	mode := r.mode
	primary := r.primary
	fallback := r.fallback
	local := r.local
	cloud := r.cloud
	r.mu.RUnlock()

	r.fbMu.Lock()
	fbReason := r.lastFallbackReason
	fbAt := r.lastFallbackAt
	r.fbMu.Unlock()

	st := RouterStatus{
		Mode:               mode,
		Primary:            primary,
		Fallback:           fallback,
		LocalAvailable:     local != nil,
		CloudAvailable:     cloud != nil && cloud.Status().State == StateReady,
		LastFallbackReason: fbReason,
	}
	if !fbAt.IsZero() {
		st.LastFallbackAt = fbAt.UTC().Format(time.RFC3339)
	}
	if cloud != nil {
		cs := cloud.Status()
		st.Cloud = &cs
	}
	return st
}

func (r *Router) recordFallback(reason string) {
	r.fbMu.Lock()
	r.lastFallbackReason = reason
	r.lastFallbackAt = time.Now()
	r.fbMu.Unlock()
}

func (r *Router) Decide(ctx context.Context, reqs []Request) ([]Decision, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	r.mu.RLock()
	local := r.local
	cloud := r.cloud
	mode := r.mode
	primary := r.primary
	fallback := r.fallback
	totalBudget := r.totalBudget
	r.mu.RUnlock()

	if _, hasDeadline := ctx.Deadline(); !hasDeadline && totalBudget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, totalBudget)
		defer cancel()
	}

	// Enforce external-processing prohibition for sensitive or local-only requests.
	for _, req := range reqs {
		if req.LocalOnly || ContainsSensitiveData(req.State) {
			if mode == ModeCloudOnly || local == nil {
				r.recordFallback("external processing disallowed for sensitive data")
				return nil, errors.New("external cloud processing disallowed for sensitive data")
			}
			return local.Decide(ctx, reqs)
		}
	}

	order := r.executionOrder(mode, primary, fallback, local, cloud)
	if len(order) == 0 {
		return nil, errors.New("no decision provider configured")
	}

	var lastErr error
	for i, kind := range order {
		if ctx.Err() != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ctx.Err()
		}
		var decs []Decision
		var err error
		switch kind {
		case ProviderKindCloud:
			decs, err = cloud.Decide(ctx, reqs)
		case ProviderKindLocal:
			decs, err = local.Decide(ctx, reqs)
		}
		if err == nil {
			if i > 0 && lastErr != nil {
				for j := range decs {
					if decs[j].Fallback == "" {
						decs[j].Fallback = "fallback from " + order[0] + ": " + lastErr.Error()
					}
				}
			}
			return decs, nil
		}
		lastErr = err
		if i+1 < len(order) {
			r.recordFallback(kind + " failed (" + err.Error() + "); using " + order[i+1])
		} else {
			r.recordFallback(kind + " failed (" + err.Error() + ")")
		}
	}
	return nil, lastErr
}

func (r *Router) executionOrder(mode, primary, fallback string, local Provider, cloud *CloudflareProvider) []string {
	canUse := func(kind string) bool {
		switch kind {
		case ProviderKindLocal:
			return local != nil
		case ProviderKindCloud:
			if cloud == nil {
				return false
			}
			st := cloud.Status().State
			// Skip cloud immediately if disabled, not configured, budget exhausted, or circuit open.
			if st == StateDisabled || st == StateNotConfigured || st == StateDailyBudgetReached {
				return false
			}
			if cloud.Status().CircuitOpen {
				return false
			}
			return true
		default:
			return false
		}
	}

	var order []string
	switch mode {
	case ModeLocalOnly:
		if canUse(ProviderKindLocal) {
			order = append(order, ProviderKindLocal)
		}
	case ModeCloudOnly:
		if canUse(ProviderKindCloud) {
			order = append(order, ProviderKindCloud)
		}
	default:
		if canUse(primary) {
			order = append(order, primary)
		}
		if fallback != ProviderKindNone && fallback != primary && canUse(fallback) {
			order = append(order, fallback)
		}
	}
	return order
}
