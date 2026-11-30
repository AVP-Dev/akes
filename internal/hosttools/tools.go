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
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RootsProvider returns the currently configured allowed host project roots.
type RootsProvider func() []string

// RegisterTools registers host.info and host.browse as read-only tools in reg.
func RegisterTools(reg *tools.Registry, repoDir string, rootsFn RootsProvider) error {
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
			return map[string]any{
				"hostname":              hn,
				"os":                    runtime.GOOS,
				"arch":                  runtime.GOARCH,
				"cpus":                  runtime.NumCPU(),
				"home_dir":              home,
				"now_local":             now.Format(time.RFC3339),
				"now_utc":               now.UTC().Format(time.RFC3339),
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
			absTarget, roots, err := resolveAllowedPath(ctx, rawPath, repoDir, rootsFn)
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
			absTarget, _, err := resolveAllowedPath(ctx, rawPath, repoDir, rootsFn)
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
		Description: "Build a safe, non-destructive cleanup or folder-organization plan for items inside allowed_project_roots. Never deletes or moves files automatically; returns exact paths, reclaimable size, and risk level for explicit user approval.",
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
				absP, _, err := resolveAllowedPath(ctx, p, repoDir, rootsFn)
				if err != nil || absP == "" {
					return nil, fmt.Errorf("invalid or disallowed path %q: %v", p, err)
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

func resolveAllowedPath(ctx context.Context, rawPath, repoDir string, rootsFn RootsProvider) (string, []string, error) {
	rawPath = strings.TrimSpace(rawPath)
	var roots []string
	if rootsFn != nil {
		roots = expandRoots(rootsFn())
	}
	userID := domain.UserIDFromContext(ctx)
	if repoDir != "" && userID != "" {
		if abs, err := filepath.Abs(filepath.Join(repoDir, userID)); err == nil {
			roots = append(roots, abs)
		}
	}
	if rawPath == "" {
		return "", roots, nil
	}
	target := expandTilde(rawPath)
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", roots, security.ErrPathTraversal
	}
	if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = realTarget
	}
	if !isInsideAnyRoot(absTarget, roots) {
		return "", roots, errors.New("path is outside allowed_project_roots; add the parent directory in Settings -> allowed_project_roots")
	}
	return absTarget, roots, nil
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
			return filepath.Join(home, p[2:])
		}
	}
	return p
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
