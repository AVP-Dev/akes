package policy

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

type Service struct {
	eval  *Evaluator
	store *Store
	base  Config
}

func NewService(cfg Config, store *Store, extraTrustedRoots ...string) *Service {
	base := cfg
	if len(extraTrustedRoots) > 0 {
		base.TrustedRoots = append(append([]string{}, base.TrustedRoots...), extraTrustedRoots...)
	}
	return &Service{eval: NewEvaluator(base), store: store, base: base}
}

func (s *Service) Evaluator() *Evaluator { return s.eval }
func (s *Service) Store() *Store         { return s.store }
func (s *Service) BaseConfig() Config    { return s.base }

func (s *Service) evaluatorForRequest(req Request) *Evaluator {
	roots := append([]string{}, s.base.TrustedRoots...)
	roots = append(roots, req.WorkspaceRoots...)
	// Discover project/workspace override (.akes/policy.yaml) only within trusted/workspace roots.
	startDirs := append([]string{}, req.WorkspaceRoots...)
	if strings.TrimSpace(req.Path) != "" {
		startDirs = append(startDirs, filepath.Dir(req.Path))
	}
	allowedForDiscovery := append([]string{}, s.eval.TrustedRoots()...)
	allowedForDiscovery = append(allowedForDiscovery, req.WorkspaceRoots...)
	if ov, _, ok := DiscoverOverride(startDirs, allowedForDiscovery); ok {
		cfg := s.base.ApplyOverride(ov)
		// Never allow override to remove hard-deny semantics (enforced in evaluator) or to bypass denied roots; we only merge.
		return NewEvaluator(Config{Mode: cfg.Mode, TrustedRoots: append(append([]string{}, cfg.TrustedRoots...), req.WorkspaceRoots...), DeniedRoots: append(append([]string{}, s.base.DeniedRoots...), cfg.DeniedRoots...), AllowUnrestricted: cfg.AllowUnrestricted})
	}
	if len(req.WorkspaceRoots) > 0 {
		return NewEvaluator(Config{Mode: s.base.Mode, TrustedRoots: roots, DeniedRoots: s.base.DeniedRoots, AllowUnrestricted: s.base.AllowUnrestricted})
	}
	return s.eval
}

func (s *Service) EvaluatePath(ctx context.Context, req Request) Decision {
	ev := s.evaluatorForRequest(req)
	if req.Mode == "" {
		req.Mode = ev.Mode()
	}
	d := ev.EvaluatePath(req)
	return s.maybeGrant(ctx, req, d)
}

func (s *Service) maybeGrant(ctx context.Context, req Request, d Decision) Decision {
	if d.Allowed || s.store == nil {
		return d
	}
	switch d.Code {
	case CodeDeniedOutsideRoots, CodeNeedsGrant, CodeNeedsApproval, CodeDeniedMode:
	default:
		return d
	}
	grant, err := s.store.MatchAndConsume(ctx, req, d.CanonicalPath)
	if err != nil || grant == nil {
		return d
	}
	return Decision{
		Allowed:       true,
		Code:          CodeAllowed,
		Mode:          req.Mode,
		Impact:        req.Impact,
		Path:          req.Path,
		CanonicalPath: d.CanonicalPath,
		MatchedRoot:   d.MatchedRoot,
		Rule:          "grant.one_shot_path",
		Reason:        fmt.Sprintf("%s operation allowed by one-shot grant %s", req.Impact, grant.ID),
		GrantID:       grant.ID,
	}
}

// FormatDenial returns a stable, LLM-readable denial message.
func FormatDenial(d Decision) string {
	if d.Allowed {
		return ""
	}
	path := d.CanonicalPath
	if path == "" {
		path = d.Path
	}
	action := d.RequiredAction
	if action == "" {
		action = "request explicit user confirmation or choose an allowed path"
	}
	return fmt.Sprintf(
		"ACCESS_DENIED: %s. mode=%s impact=%s path=%q rule=%s. What to do: %s.",
		d.Reason,
		d.Mode,
		d.Impact,
		path,
		d.Rule,
		action,
	)
}

// DeniedError wraps a decision as an error for tool handlers.
func DeniedError(d Decision) error {
	if d.Allowed {
		return nil
	}
	return fmt.Errorf("%s", FormatDenial(d))
}

// GrantFromDecision creates a one-shot grant request for a denied decision.
func GrantFromDecision(req Request, d Decision, reason string) Grant {
	maxUses := 1
	if req.Impact == ImpactInspect {
		maxUses = 1
	}
	return Grant{
		ConversationID: req.ConversationID,
		TaskID:         req.TaskID,
		ExecutionScope: req.ExecutionScope,
		Mode:           req.Mode,
		Impact:         req.Impact,
		Operation:      req.Operation,
		Path:           req.Path,
		CanonicalPath:  d.CanonicalPath,
		Reason:         strings.TrimSpace(reason),
		MaxUses:        maxUses,
	}
}
