package hosttools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/security"
	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RootsProvider returns the currently configured allowed host project roots.
type RootsProvider func() []string

type PolicyResolver func() *policy.Service

func effectiveRoots(repoDir string, rootsFn RootsProvider, pol *policy.Service) []string {
	var roots []string
	if rootsFn != nil {
		roots = expandRoots(rootsFn())
	}
	if pol != nil {
		roots = append(roots, pol.Evaluator().TrustedRoots()...)
	}
	return expandRoots(roots)
}

// RegisterTools registers host.info and host.browse as read-only tools in reg.
// tzResolver may be nil; host.info then reports the host local zone (ADR-039).
func RegisterTools(reg *tools.Registry, repoDir string, rootsFn RootsProvider, getPolicy PolicyResolver, tzResolver akestimezone.Resolver) error {
	if reg == nil {
		return errors.New("tool registry is required")
	}
	if err := reg.Register(tools.Tool{
		Name:        "host.info",
		Description: "Inspect the host machine where AKES is running (hostname, OS/arch, CPU count, home directory, and allowed host project roots).",
		AccessLevel: domain.AccessRead,
		Timeout:     5 * time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			hn, _ := os.Hostname()
			home, _ := os.UserHomeDir()
			var roots []string
			if rootsFn != nil {
				roots = rootsFn()
			}
			now := time.Now()
			effective := akestimezone.Resolution{Location: time.Local, IANAName: time.Local.String(), Source: akestimezone.SourceHost}
			if tzResolver != nil {
				res := tzResolver.LocationForUser(context.Background(), "")
				if res.Location != nil {
					effective = res
					if effective.IANAName == "" {
						effective.IANAName = effective.Location.String()
					}
				}
			}
			return map[string]any{
				"hostname":              hn,
				"os":                    runtime.GOOS,
				"arch":                  runtime.GOARCH,
				"cpus":                  runtime.NumCPU(),
				"home_dir":              home,
				"now_local":             now.Format(time.RFC3339),
				"now_utc":               now.UTC().Format(time.RFC3339),
				"now_effective":         now.In(effective.Location).Format(time.RFC3339),
				"timezone":              effective.IANAName,
				"timezone_source":       string(effective.Source),
				"allowed_project_roots": roots,
			}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "host.browse",
		Description: "List files and subdirectories inside an allowed host directory (configured in allowed_project_roots or the user's repository directory). Sensitive files and dot-secrets are hidden. For read-only inspection of other host paths (e.g. /mnt/storage or ~/work), use terminal_exec with ls or find.",
		AccessLevel: domain.AccessRead,
		Timeout:     10 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Directory path on the host to list. If omitted, lists the configured allowed roots.",
				},
			},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			rawPath, _ := args["path"].(string)
			var pol *policy.Service
			if getPolicy != nil {
				pol = getPolicy()
			}
			absTarget, roots, err := resolveAllowedPath(ctx, rawPath, repoDir, rootsFn, pol, policy.ImpactInspect, "host.browse")
			if err != nil {
				return nil, err
			}
			if absTarget == "" {
				return map[string]any{
					"allowed_roots": roots,
					"hint":          "Pass one of allowed_roots (or a subdirectory inside it) as 'path'. Configure additional roots in Settings -> allowed_project_roots.",
				}, nil
			}
			entries, err := os.ReadDir(absTarget)
			if err != nil {
				return nil, err
			}
			type entryView struct {
				Name  string `json:"name"`
				IsDir bool   `json:"is_dir"`
				Size  int64  `json:"size,omitempty"`
			}
			out := make([]entryView, 0, len(entries))
			for _, e := range entries {
				name := e.Name()
				if isSensitiveName(name) {
					continue
				}
				var sz int64
				if !e.IsDir() {
					if info, iErr := e.Info(); iErr == nil {
						sz = info.Size()
					}
				}
				out = append(out, entryView{Name: name, IsDir: e.IsDir(), Size: sz})
			}
			sort.Slice(out, func(i, j int) bool {
				if out[i].IsDir != out[j].IsDir {
					return out[i].IsDir
				}
				return out[i].Name < out[j].Name
			})
			return map[string]any{
				"path":    absTarget,
				"entries": out,
			}, nil
		},
	}); err != nil {
		return err
	}

	if err := reg.Register(tools.Tool{
		Name:        "host.disk_usage",
		Description: "Analyze disk usage inside an allowed host directory, ranking top-level folders/files by size and classifying caches/build artifacts with safety hints for cleanup.",
		AccessLevel: domain.AccessRead,
		Timeout:     30 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Allowed host directory path to analyze.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Max top entries to return (default 20, max 50).",
				},
			},
			"required":             []string{"path"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			rawPath, _ := args["path"].(string)
			var pol *policy.Service
			if getPolicy != nil {
				pol = getPolicy()
			}
			absTarget, _, err := resolveAllowedPath(ctx, rawPath, repoDir, rootsFn, pol, policy.ImpactInspect, "host.disk_usage")
			if err != nil {
				return nil, err
			}
			if absTarget == "" {
				return nil, errors.New("path is required")
			}
			limit := 20
			if l, ok := args["limit"].(float64); ok && l > 0 {
				limit = int(l)
			}
			if limit > 50 {
				limit = 50
			}
			return scanDiskUsage(ctx, absTarget, limit)
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "host.cleanup_plan",
		Description: "Build a safe cleanup or folder-organization proposal for items inside allowed_project_roots. This only describes actions; it never deletes or moves files. Use only when the user asks for a cleanup or organization plan.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     15 * time.Second,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"actions": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path":        map[string]any{"type": "string"},
							"operation":   map[string]any{"type": "string", "enum": []string{"delete", "archive", "move"}},
							"destination": map[string]any{"type": "string"},
							"reason":      map[string]any{"type": "string"},
						},
						"required": []string{"path", "operation", "reason"},
					},
				},
			},
			"required":             []string{"actions"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			rawActions, _ := args["actions"].([]any)
			if len(rawActions) == 0 {
				return nil, errors.New("at least one cleanup action is required")
			}
			type plannedItem struct {
				Path        string `json:"path"`
				Operation   string `json:"operation"`
				Destination string `json:"destination,omitempty"`
				Reason      string `json:"reason"`
				Bytes       int64  `json:"bytes"`
				Human       string `json:"human"`
				Risk        string `json:"risk"`
				SafetyHint  string `json:"safety_hint"`
			}
			plan := make([]plannedItem, 0, len(rawActions))
			var totalBytes int64
			for _, ra := range rawActions {
				m, ok := ra.(map[string]any)
				if !ok {
					continue
				}
				p, _ := m["path"].(string)
				op, _ := m["operation"].(string)
				dest, _ := m["destination"].(string)
				reason, _ := m["reason"].(string)
				var pol *policy.Service
				if getPolicy != nil {
					pol = getPolicy()
				}
				// cleanup_plan only *describes* destructive actions, so it is
				// evaluated as inspect for the metadata read. However, unlike a
				// plain read, a cleanup proposal must never target paths
				// outside trusted/workspace roots: ImpactInspect allows
				// outside paths by design, and on Windows a unix-style
				// "/etc/passwd" canonicalizes under the cwd volume, which
				// previously slipped past the hard-deny list. Require the
				// canonical path to be inside an allowed root explicitly.
				absP, roots, err := resolveAllowedPath(ctx, p, repoDir, rootsFn, pol, policy.ImpactInspect, "host.cleanup_plan")
				if err != nil || absP == "" {
					return nil, fmt.Errorf("invalid or disallowed path %q: %v", p, err)
				}
				insideAllowedRoot := false
				for _, root := range roots {
					if policy.IsWithin(root, absP) {
						insideAllowedRoot = true
						break
					}
				}
				if !insideAllowedRoot {
					return nil, fmt.Errorf("invalid or disallowed path %q: cleanup plan targets must be inside allowed_project_roots/trusted roots", p)
				}
				if isSensitiveName(filepath.Base(absP)) || security.IsSensitivePath(absP) {
					return nil, fmt.Errorf("refusing cleanup plan on sensitive path %q", absP)
				}
				sz, _ := dirOrFileSize(ctx, absP, 5000)
				totalBytes += sz
				cat, hint := classifyPath(filepath.Base(absP))
				risk := "medium"
				if op == "move" || op == "archive" {
					risk = "low"
				} else if cat == "cache_or_build" {
					risk = "low"
				} else if cat == "vcs_or_config" {
					risk = "high"
				}
				plan = append(plan, plannedItem{
					Path:        absP,
					Operation:   op,
					Destination: strings.TrimSpace(dest),
					Reason:      strings.TrimSpace(reason),
					Bytes:       sz,
					Human:       humanBytes(sz),
					Risk:        risk,
					SafetyHint:  hint,
				})
			}
			return map[string]any{
				"status":            "awaiting_user_approval",
				"dry_run":           true,
				"total_reclaimable": humanBytes(totalBytes),
				"total_bytes":       totalBytes,
				"actions":           plan,
			}, nil
		},
	})
}

func resolveAllowedPath(ctx context.Context, rawPath, repoDir string, rootsFn RootsProvider, pol *policy.Service, impact policy.Impact, op string) (string, []string, error) {
	rawPath = strings.TrimSpace(rawPath)
	var roots []string
	if rootsFn != nil {
		roots = expandRoots(rootsFn())
	}
	if pol != nil {
		roots = append(roots, pol.Evaluator().TrustedRoots()...)
	}
	userRepoRoot := ""
	if uid := domain.UserIDFromContext(ctx); uid != "" && strings.TrimSpace(repoDir) != "" {
		userRepoRoot = filepath.Join(repoDir, uid)
		roots = append(roots, userRepoRoot)
	}
	roots = expandRoots(roots)
	if rawPath == "" {
		return "", roots, nil
	}
	// Expand ~ for display/compat; canonicalization also handles it.
	if strings.HasPrefix(rawPath, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			rawPath = filepath.Join(home, strings.TrimPrefix(rawPath, "~"))
		}
	}
	if pol != nil {
		req := policy.Request{
			Impact:         impact,
			Operation:      op,
			Path:           rawPath,
			PathKind:       policy.PathAny,
			WorkspaceRoots: roots,
			UserID:         domain.UserIDFromContext(ctx),
			ConversationID: domain.ConversationID(ctx),
			ExecutionScope: domain.ExecutionScopeID(ctx),
			TaskID:         domain.TaskID(ctx),
		}
		dec := pol.EvaluatePath(ctx, req)
		if !dec.Allowed {
			return "", roots, policy.DeniedError(dec)
		}
		return dec.CanonicalPath, roots, nil
	}
	// Fail-closed: no policy service configured.
	return "", roots, policy.DeniedError(policy.Decision{
		Allowed: false, Code: policy.CodeDeniedInvalidPath, Impact: impact, Path: rawPath,
		Rule: "policy.unconfigured", Reason: "policy service is not configured",
		RequiredAction: "configure policy service before using host tools",
	})
}

func expandRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if abs, err := filepath.Abs(expandTilde(r)); err == nil {
			if real, rErr := filepath.EvalSymlinks(abs); rErr == nil {
				abs = real
			}
			if abs != string(filepath.Separator) {
				out = append(out, abs)
			}
		}
	}
	return out
}

type usageEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	IsDir      bool   `json:"is_dir"`
	Bytes      int64  `json:"bytes"`
	Human      string `json:"human"`
	Category   string `json:"category"`
	SafetyHint string `json:"safety_hint"`
}

func scanDiskUsage(ctx context.Context, root string, limit int) (map[string]any, error) {
	dirEntries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var entries []usageEntry
	var total int64
	truncated := false
	budget := 20000
	for _, de := range dirEntries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := de.Name()
		if isSensitiveName(name) {
			continue
		}
		full := filepath.Join(root, name)
		var sz int64
		if de.IsDir() {
			s, rem := dirOrFileSize(ctx, full, budget)
			sz = s
			if rem <= 0 {
				truncated = true
			}
			budget = rem
		} else if info, iErr := de.Info(); iErr == nil {
			sz = info.Size()
		}
		total += sz
		cat, hint := classifyPath(name)
		entries = append(entries, usageEntry{
			Name:       name,
			Path:       full,
			IsDir:      de.IsDir(),
			Bytes:      sz,
			Human:      humanBytes(sz),
			Category:   cat,
			SafetyHint: hint,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Bytes > entries[j].Bytes
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return map[string]any{
		"path":        root,
		"total_bytes": total,
		"total_human": humanBytes(total),
		"truncated":   truncated,
		"entries":     entries,
	}, nil
}

func dirOrFileSize(ctx context.Context, p string, budget int) (int64, int) {
	info, err := os.Lstat(p)
	if err != nil {
		return 0, budget
	}
	if !info.IsDir() {
		return info.Size(), budget - 1
	}
	var total int64
	_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, wErr error) error {
		if ctx.Err() != nil || budget <= 0 {
			return fs.SkipAll
		}
		if wErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if isSensitiveName(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		budget--
		if !d.IsDir() {
			if fi, fErr := d.Info(); fErr == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, budget
}

func classifyPath(name string) (category, hint string) {
	ln := strings.ToLower(name)
	switch ln {
	case "node_modules", ".cache", "target", "dist", "build", "__pycache__", ".pytest_cache", ".venv", "venv", "tmp":
		return "cache_or_build", "safe_to_rebuild_or_clean"
	case ".git":
		return "vcs_or_config", "keep_active_data"
	}
	if strings.HasSuffix(ln, ".log") || strings.HasSuffix(ln, ".tmp") || strings.HasSuffix(ln, ".bak") {
		return "logs_or_temp", "safe_to_clean_if_old"
	}
	if strings.HasSuffix(ln, ".tar.gz") || strings.HasSuffix(ln, ".zip") || strings.HasSuffix(ln, ".iso") {
		return "archive_or_image", "review_before_delete"
	}
	return "data", "review_before_delete"
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func expandTilde(p string) string {
	if strings.HasPrefix(p, "~/") || p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
	}
	return p
}

func isInsideAnyRoot(target string, roots []string) bool {
	for _, r := range roots {
		rel, err := filepath.Rel(r, target)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func isSensitiveName(name string) bool {
	ln := strings.ToLower(name)
	if ln == ".ssh" || ln == ".gnupg" || ln == ".aws" || ln == ".env" || strings.HasPrefix(ln, ".env.") || ln == ".akes.master.key" {
		return true
	}
	return false
}
