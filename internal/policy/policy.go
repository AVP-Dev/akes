package policy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AVP-Dev/akes/internal/domain"
)

type Mode string

const (
	ModeSafe         Mode = "safe"
	ModeAutonomous   Mode = "autonomous"
	ModeUnrestricted Mode = "unrestricted"
)

func ParseMode(v string) Mode {
	switch Mode(strings.ToLower(strings.TrimSpace(v))) {
	case ModeSafe:
		return ModeSafe
	case ModeUnrestricted:
		return ModeUnrestricted
	case ModeAutonomous:
		return ModeAutonomous
	default:
		return ModeAutonomous
	}
}

func (m Mode) Valid() bool {
	switch m {
	case ModeSafe, ModeAutonomous, ModeUnrestricted:
		return true
	default:
		return false
	}
}

type Impact string

const (
	ImpactInspect     Impact = "inspect"
	ImpactAdditive    Impact = "additive"
	ImpactModify      Impact = "modify"
	ImpactDestructive Impact = "destructive"
)

func (i Impact) Rank() int {
	switch i {
	case ImpactInspect:
		return 0
	case ImpactAdditive:
		return 1
	case ImpactModify:
		return 2
	case ImpactDestructive:
		return 3
	default:
		return 99
	}
}

type DecisionCode string

const (
	CodeAllowed            DecisionCode = "allowed"
	CodeDeniedMode         DecisionCode = "denied_mode"
	CodeDeniedOutsideRoots DecisionCode = "denied_outside_trusted_roots"
	CodeDeniedRoot         DecisionCode = "denied_root"
	CodeDeniedHard         DecisionCode = "denied_hard_path"
	CodeDeniedSensitive    DecisionCode = "denied_sensitive_path"
	CodeDeniedInvalidPath  DecisionCode = "denied_invalid_path"
	CodeNeedsApproval      DecisionCode = "needs_approval"
	CodeNeedsGrant         DecisionCode = "needs_path_grant"
)

type Decision struct {
	Allowed        bool         `json:"allowed"`
	Code           DecisionCode `json:"code"`
	Mode           Mode         `json:"mode"`
	Impact         Impact       `json:"impact"`
	Path           string       `json:"path,omitempty"`
	CanonicalPath  string       `json:"canonical_path,omitempty"`
	MatchedRoot    string       `json:"matched_root,omitempty"`
	Rule           string       `json:"rule"`
	Reason         string       `json:"reason"`
	RequiredAction string       `json:"required_action,omitempty"`
	GrantID        string       `json:"grant_id,omitempty"`
}

func (d Decision) Error() string {
	if d.Allowed {
		return ""
	}
	path := d.CanonicalPath
	if path == "" {
		path = d.Path
	}
	action := d.RequiredAction
	if action == "" {
		action = "no automatic action available"
	}
	return fmt.Sprintf("policy denied (%s): %s; mode=%s impact=%s path=%s rule=%s; required_action=%s",
		d.Code, d.Reason, d.Mode, d.Impact, path, d.Rule, action)
}

type PathKind string

const (
	PathAny       PathKind = "any"
	PathMustExist PathKind = "must_exist"
	PathMayCreate PathKind = "may_create"
)

type Request struct {
	Mode           Mode
	Impact         Impact
	Operation      string
	Path           string
	PathKind       PathKind
	WorkspaceRoots []string
	UserID         string
	ConversationID string
	ExecutionScope string
	TaskID         string
}

type Config struct {
	Mode              Mode     `yaml:"mode,omitempty" json:"mode,omitempty"`
	TrustedRoots      []string `yaml:"trusted_roots,omitempty" json:"trusted_roots,omitempty"`
	DeniedRoots       []string `yaml:"denied_roots,omitempty" json:"denied_roots,omitempty"`
	AllowUnrestricted *bool    `yaml:"allow_unrestricted,omitempty" json:"allow_unrestricted,omitempty"`
}

func (c Config) EffectiveMode() Mode {
	m := ParseMode(string(c.Mode))
	if m == "" {
		return ModeAutonomous
	}
	return m
}

func (c Config) UnrestrictedAllowed() bool {
	if c.AllowUnrestricted == nil {
		return true
	}
	return *c.AllowUnrestricted
}

type Evaluator struct {
	cfg          Config
	trustedRoots []string
	deniedRoots  []string
}

func NewEvaluator(cfg Config, extraTrustedRoots ...string) *Evaluator {
	trusted := append([]string(nil), cfg.TrustedRoots...)
	trusted = append(trusted, extraTrustedRoots...)
	denied := append([]string(nil), cfg.DeniedRoots...)
	return &Evaluator{
		cfg:          cfg,
		trustedRoots: normalizeRoots(trusted),
		deniedRoots:  normalizeRoots(denied),
	}
}

func (e *Evaluator) Mode() Mode { return e.cfg.EffectiveMode() }

func (e *Evaluator) TrustedRoots() []string { return append([]string(nil), e.trustedRoots...) }
func (e *Evaluator) DeniedRoots() []string  { return append([]string(nil), e.deniedRoots...) }

func (e *Evaluator) EvaluatePath(req Request) Decision {
	mode := req.Mode
	if mode == "" {
		mode = e.cfg.EffectiveMode()
	}
	if !mode.Valid() {
		mode = ModeAutonomous
	}
	impact := req.Impact
	if impact == "" {
		impact = ImpactInspect
	}
	if strings.TrimSpace(req.Path) == "" {
		return Decision{Allowed: false, Code: CodeDeniedInvalidPath, Mode: mode, Impact: impact, Rule: "path.required", Reason: "path is required", RequiredAction: "provide an explicit target path"}
	}

	canonical, err := CanonicalizePath(req.Path, req.PathKind)
	if err != nil {
		return Decision{Allowed: false, Code: CodeDeniedInvalidPath, Mode: mode, Impact: impact, Path: req.Path, Rule: "path.canonicalize", Reason: err.Error(), RequiredAction: "provide a valid absolute or relative path without symlink escapes"}
	}

	if rule, reason := hardDenyReason(canonical); rule != "" {
		return Decision{Allowed: false, Code: CodeDeniedHard, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, Rule: rule, Reason: reason, RequiredAction: "choose a non-system target path inside an allowed workspace or trusted root"}
	}

	for _, root := range e.deniedRoots {
		if isWithin(root, canonical) {
			return Decision{Allowed: false, Code: CodeDeniedRoot, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: root, Rule: "roots.denied", Reason: "path is inside denied_roots", RequiredAction: "choose a path outside denied_roots or update policy configuration explicitly"}
		}
	}

	matchedTrusted := ""
	for _, root := range e.trustedRoots {
		if isWithin(root, canonical) {
			matchedTrusted = root
			break
		}
	}
	for _, root := range normalizeRoots(req.WorkspaceRoots) {
		if matchedTrusted == "" && isWithin(root, canonical) {
			matchedTrusted = root
			break
		}
	}

	// Mode/impact policy.
	switch mode {
	case ModeSafe:
		if impact != ImpactInspect {
			return Decision{Allowed: false, Code: CodeDeniedMode, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "mode.safe", Reason: "safe mode allows inspect-only operations", RequiredAction: "switch to autonomous mode for additive/modify operations inside trusted roots, or request explicit approval for destructive/out-of-scope actions"}
		}
	case ModeAutonomous:
		// allow inspect/additive/modify inside trusted roots; destructive or outside roots need approval/grant.
	case ModeUnrestricted:
		if !e.cfg.UnrestrictedAllowed() {
			return Decision{Allowed: false, Code: CodeDeniedMode, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "mode.unrestricted_disabled", Reason: "unrestricted mode is disabled by configuration", RequiredAction: "use autonomous mode with an explicit one-shot grant or enable allow_unrestricted in config"}
		}
	}

	outsideTrusted := matchedTrusted == ""

	if impact == ImpactDestructive {
		// Destructive actions always require explicit approval / one-shot grant, even inside trusted roots.
		// Hard denies above still block critical system paths/patterns.
		if outsideTrusted {
			return Decision{Allowed: false, Code: CodeNeedsGrant, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, Rule: "roots.trusted.outside_destructive", Reason: "destructive operation outside trusted_roots requires explicit approval", RequiredAction: fmt.Sprintf("request explicit approval and a one-shot DESTRUCTIVE grant for %s (only after listing exact candidate paths)", canonical)}
		}
		return Decision{Allowed: false, Code: CodeNeedsApproval, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "impact.destructive", Reason: "destructive operations require explicit approval", RequiredAction: fmt.Sprintf("request explicit approval for destructive action on %s (one-shot grant after confirmation)", canonical)}
	}

	if impact == ImpactInspect {
		// INSPECT: no confirmation, no mutation. Hard denies / denied_roots already applied above.
		if outsideTrusted {
			return Decision{Allowed: true, Code: CodeAllowed, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, Rule: "impact.inspect.readonly", Reason: "inspect operation allowed (read-only, no mutation); path is outside trusted_roots but not hard-denied"}
		}
		return Decision{Allowed: true, Code: CodeAllowed, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "impact.inspect", Reason: "inspect operation allowed (read-only, no mutation)"}
	}

	if mode == ModeSafe {
		if outsideTrusted {
			return Decision{Allowed: false, Code: CodeNeedsGrant, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, Rule: "mode.safe.outside_trusted", Reason: "safe mode blocks non-inspect operations outside trusted_roots", RequiredAction: fmt.Sprintf("switch to autonomous mode for work inside trusted roots, or request explicit approval and a one-shot %s grant for %s", strings.ToUpper(string(impact)), canonical)}
		}
		return Decision{Allowed: false, Code: CodeDeniedMode, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "mode.safe", Reason: "safe mode allows inspect-only operations", RequiredAction: "switch to autonomous mode for additive/modify operations inside trusted roots, or request explicit approval"}
	}

	// autonomous/unrestricted
	if mode == ModeUnrestricted && !e.cfg.UnrestrictedAllowed() {
		return Decision{Allowed: false, Code: CodeDeniedMode, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "mode.unrestricted_disabled", Reason: "unrestricted mode is disabled by configuration", RequiredAction: "use autonomous mode with an explicit one-shot grant or enable policy.allow_unrestricted in config"}
	}

	if outsideTrusted {
		// ADDITIVE/MODIFY outside trusted roots require explicit approval or one-shot grant.
		return Decision{Allowed: false, Code: CodeNeedsGrant, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, Rule: "roots.trusted.outside", Reason: "path is outside trusted_roots/workspace roots", RequiredAction: fmt.Sprintf("request explicit approval and a one-shot %s grant for %s, or add the directory to trusted_roots/allowed_project_roots", strings.ToUpper(string(impact)), canonical)}
	}

	// ADDITIVE/MODIFY inside trusted roots in autonomous/unrestricted: allowed.
	return Decision{Allowed: true, Code: CodeAllowed, Mode: mode, Impact: impact, Path: req.Path, CanonicalPath: canonical, MatchedRoot: matchedTrusted, Rule: "roots.trusted.allowed", Reason: fmt.Sprintf("%s operation allowed inside trusted root", impact)}
}

// CanonicalizePath resolves symlinks and normalizes a path. For non-existent targets it resolves
// the nearest existing ancestor and rejoins the remaining tail, preventing symlink escapes.
func CanonicalizePath(raw string, kind PathKind) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("path contains NUL byte")
	}
	expanded := expandTilde(raw)
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path: %w", err)
	}
	abs = filepath.Clean(abs)

	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		// permission or other errors - fail closed
		return "", fmt.Errorf("resolve path: %w", err)
	}
	if kind == PathMustExist {
		return "", fmt.Errorf("path does not exist: %s", abs)
	}

	// Walk up to nearest existing ancestor.
	ancestor := abs
	var tail []string
	for {
		parent := filepath.Dir(ancestor)
		base := filepath.Base(ancestor)
		if parent == ancestor {
			// Reached filesystem root without finding an existing ancestor? root should exist, but be safe.
			if _, err := os.Lstat(ancestor); err == nil {
				// ancestor itself exists (e.g. root) - nothing to prepend except maybe base
				if base != "." && base != string(filepath.Separator) {
					tail = append([]string{base}, tail...)
				}
				break
			}
			return "", fmt.Errorf("no existing ancestor for path: %s", abs)
		}
		tail = append([]string{base}, tail...)
		ancestor = parent
		if _, err := os.Lstat(ancestor); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect path ancestor: %w", err)
		}
		// continue walking up
	}
	resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", fmt.Errorf("resolve existing ancestor: %w", err)
	}
	joined := filepath.Clean(filepath.Join(append([]string{resolvedAncestor}, tail...)...))
	// Final safety: ensure still within resolved ancestor root context by re-cleaning; no symlink remains in tail because tail didn't exist.
	_ = kind
	return joined, nil
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func normalizeRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	seen := map[string]bool{}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		canonical, err := CanonicalizePath(r, PathMayCreate)
		if err != nil {
			// Best-effort fallback for weird paths.
			r = expandTilde(r)
			abs, absErr := filepath.Abs(r)
			if absErr != nil {
				continue
			}
			if real, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
				abs = real
			}
			canonical = filepath.Clean(abs)
		}
		if canonical == "" || seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	return out
}

func isWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func hardDenyReason(canonical string) (rule, reason string) {
	clean := filepath.Clean(canonical)
	// Normalize macOS /private prefix for comparisons.
	compare := clean
	if runtime.GOOS == "darwin" && strings.HasPrefix(compare, "/private/") {
		compare = strings.TrimPrefix(compare, "/private")
	}
	// Exact/ancestor hard denies. Never include "/" alone: it would deny every absolute path.
	hard := []string{"/etc", "/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/lib", "/usr/libexec", "/System", "/Library", "/private/etc", "/private/var/db", "/private/var/root", "/proc", "/sys", "/dev", "/boot", "/root", "/var/run", "/var/db"}
	for _, p := range hard {
		if compare == p || isWithin(p, compare) {
			return "hard_deny.system_path", fmt.Sprintf("system path is protected by hard deny (%s)", p)
		}
	}
	// Also deny the filesystem root itself as a target for mutation-ish path operations.
	if compare == "/" {
		return "hard_deny.system_path", "filesystem root is protected by hard deny"
	}
	// Protect AKES data/config secrets by path name patterns.
	base := strings.ToLower(filepath.Base(clean))
	if base == ".akes.master.key" || base == "akes.yaml" || base == "akes.runtime.yaml" {
		return "hard_deny.akes_secret", "AKES config/secret file is protected"
	}
	return "", ""
}

// HardDenyReason exposes hard-deny evaluation for callers that need path-only checks.
func HardDenyReason(canonical string) (rule, reason string) { return hardDenyReason(canonical) }

func IsWithin(root, target string) bool { return isWithin(root, target) }

// ModeFromContext is a placeholder for future per-session overrides; currently returns configured mode.
func ModeFromContext(_ context.Context, fallback Mode) Mode { return fallback }

// NowUTC returns current UTC time; isolated for tests.
var NowUTC = func() time.Time { return time.Now().UTC() }

// UserOwnedPath returns true when path is inside user-owned workspace/repo roots supplied by caller.
func UserOwnedPath(path string, roots []string) bool {
	canonical, err := CanonicalizePath(path, PathAny)
	if err != nil {
		return false
	}
	for _, root := range normalizeRoots(roots) {
		if isWithin(root, canonical) {
			return true
		}
	}
	return false
}

// PathNamedInText reports whether candidate appears in text as a whole path token, i.e. not as a
// prefix/substring of a longer path. It is used to confirm that the user explicitly named an exact
// path in the current turn before auto-issuing a one-shot grant (prevents e.g. authorizing
// "/data/backup" from the request "delete /data/backup2"). Returns false for trivial candidates.
func PathNamedInText(text, candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || candidate == "/" || candidate == "~" || candidate == "." {
		return false
	}
	if text == "" {
		return false
	}
	for idx := 0; idx <= len(text)-len(candidate); {
		j := strings.Index(text[idx:], candidate)
		if j < 0 {
			return false
		}
		start := idx + j
		end := start + len(candidate)
		if pathBoundaryBefore(text, start) && pathBoundaryAfter(text, end) {
			return true
		}
		idx = start + 1
	}
	return false
}

func pathBoundaryBefore(text string, start int) bool {
	if start <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:start])
	return !isPathContinuation(r)
}

func pathBoundaryAfter(text string, end int) bool {
	if end >= len(text) {
		return true
	}
	r, size := utf8.DecodeRuneInString(text[end:])
	// A trailing slash denotes the same directory (e.g. "/work/" == "/work"), but a slash that is
	// followed by another path segment ("/work/child") is a sub-path and must not auto-authorize.
	if r == '/' {
		rest := text[end+size:]
		if rest == "" {
			return true
		}
		next, _ := utf8.DecodeRuneInString(rest)
		return !isPathContinuation(next)
	}
	return !isPathContinuation(r)
}

// isPathContinuation reports whether r could be part of the same path token. A path named in free
// text must be bounded by non-path characters (whitespace, punctuation, quotes) on both sides.
func isPathContinuation(r rune) bool {
	if r == '_' || r == '-' || r == '.' || r == '/' || r == '~' {
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// RequireAuthenticated rejects anonymous policy mutations.
func RequireAuthenticated(ctx context.Context) (string, error) {
	userID := domain.UserIDFromContext(ctx)
	if strings.TrimSpace(userID) == "" {
		return "", errors.New("authenticated user required")
	}
	return userID, nil
}
