package hosttools

import (
	"context"
	"errors"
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
			return map[string]any{
				"hostname":              hn,
				"os":                    runtime.GOOS,
				"arch":                  runtime.GOARCH,
				"cpus":                  runtime.NumCPU(),
				"home_dir":              home,
				"allowed_project_roots": roots,
			}, nil
		},
	}); err != nil {
		return err
	}

	return reg.Register(tools.Tool{
		Name:        "host.browse",
		Description: "List files and subdirectories inside an allowed host directory (configured in allowed_project_roots or the user's repository directory). Sensitive files and dot-secrets are hidden.",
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
				return map[string]any{
					"allowed_roots": roots,
					"hint":          "Pass one of allowed_roots (or a subdirectory inside it) as 'path'. Configure additional roots in Settings -> allowed_project_roots.",
				}, nil
			}
			target := expandTilde(rawPath)
			absTarget, err := filepath.Abs(target)
			if err != nil {
				return nil, security.ErrPathTraversal
			}
			if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
				absTarget = realTarget
			}
			if !isInsideAnyRoot(absTarget, roots) {
				return nil, errors.New("path is outside allowed_project_roots; add the parent directory in Settings -> Разрешённые папки хоста")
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
	})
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
