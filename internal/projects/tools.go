package projects

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RegisterTools mounts project.*, fs.*, git.*, and github.* tools into the Tool Registry.
func RegisterTools(reg *tools.Registry, svc *Service, gitClient *git.Client, ghClient *github.Client) error {
	resolveRepoDir := func(ctx context.Context, projectID string) (string, error) {
		p, err := svc.Get(ctx, projectID)
		if err != nil {
			return "", err
		}
		if p.LocalPath == "" {
			return "", errors.New("project has no local_path")
		}
		return svc.ValidateUserLocalPath(ctx, p.LocalPath)
	}

	list := []tools.Tool{
		{
			Name:        "project.areas",
			Description: "List the authenticated user's named workspace-area folders under their AKES repository root. This is path-derived organization; it does not expose other users' roots or arbitrary host directories.",
			AccessLevel: domain.AccessRead,
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				return svc.ListWorkspaceAreas(ctx)
			},
		},
		{
			Name:        "project.area.create",
			Description: "Create a single named workspace-area directory inside the authenticated user's repository root. Use only a short directory name, never an arbitrary path. Existing directories are not modified.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"name": map[string]any{"type": "string"}},
				"required":   []string{"name"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				name, _ := args["name"].(string)
				return svc.CreateWorkspaceArea(ctx, name)
			},
		},
		{
			Name:        "project.list",
			Description: "List registered projects.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"query": map[string]any{"type": "string"}},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				q, _ := args["query"].(string)
				return svc.List(ctx, q)
			},
		},
		{
			Name:        "project.find",
			Description: "Find a project by ID, slug, name, or GitHub full name.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"ref": map[string]any{"type": "string"}},
				"required":   []string{"ref"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.Find(ctx, args["ref"].(string))
			},
		},
		{
			Name:        "project.info",
			Description: "Get detailed project information by ID.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return svc.Get(ctx, args["project_id"].(string))
			},
		},
		{
			Name:        "project.register",
			Description: "Register an existing local/GitHub project or create and initialize a new local project directory (inside allowed_project_roots or user repository root).",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":              map[string]any{"type": "string"},
					"github_full_name":  map[string]any{"type": "string"},
					"local_path":        map[string]any{"type": "string"},
					"description":       map[string]any{"type": "string"},
					"create_if_missing": map[string]any{"type": "boolean", "description": "Create and initialize the directory if local_path does not exist yet."},
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				ghName, _ := args["github_full_name"].(string)
				if ghName != "" {
					return svc.RegisterFromGitHub(ctx, ghName)
				}
				name, _ := args["name"].(string)
				lp, _ := args["local_path"].(string)
				desc, _ := args["description"].(string)
				createIfMissing, _ := args["create_if_missing"].(bool)
				return svc.Register(ctx, RegisterInput{
					Name:         name,
					LocalPath:    lp,
					Description:  desc,
					InitLocalDir: lp == "" || createIfMissing,
				})
			},
		},
		{
			Name:        "project.resolve",
			Description: "Resolve a project by name/ref across registered projects, local filesystem (trusted roots + user repo dir), and GitHub. Returns candidates with source; never clones or mutates. If multiple candidates, ask the user to pick.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"name_or_ref": map[string]any{"type": "string"}},
				"required":   []string{"name_or_ref"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				ref, _ := args["name_or_ref"].(string)
				return svc.ResolveCandidates(ctx, ref)
			},
		},
		{
			Name:        "project.create",
			Description: "Create a new project folder (optionally git-initialized) in a chosen parent directory and register it. parent_path defaults to the user repository root.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":        map[string]any{"type": "string"},
					"parent_path": map[string]any{"type": "string"},
					"git_init":    map[string]any{"type": "boolean"},
				},
				"required": []string{"name"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				name, _ := args["name"].(string)
				parent, _ := args["parent_path"].(string)
				gitInit := false
				if v, ok := args["git_init"].(bool); ok {
					gitInit = v
				}
				return svc.CreateProjectFolder(ctx, name, parent, gitInit)
			},
		},
		{
			Name:        "project.clone",
			Description: "Clone a Git repository into a local directory (inside trusted roots/allowed_project_roots or the user repository root) and register it. target_dir may be omitted to use the user repository root with a derived folder name. Runs silently inside trusted roots in autonomous mode.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"remote_url": map[string]any{"type": "string", "description": "Git remote URL to clone."},
					"target_dir": map[string]any{"type": "string", "description": "Local destination directory (optional)."},
					"name":       map[string]any{"type": "string", "description": "Optional project display name."},
				},
				"required": []string{"remote_url"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				remoteURL, _ := args["remote_url"].(string)
				target, _ := args["target_dir"].(string)
				name, _ := args["name"].(string)
				return svc.CloneProject(ctx, remoteURL, target, name)
			},
		},
		{
			Name:        "project.activate",
			Description: "Bind a registered project to the current conversation (uses conversation.bind_project). Returns the project so the agent can bind it.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id":  map[string]any{"type": "string"},
					"name_or_ref": map[string]any{"type": "string"},
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				if pid, _ := args["project_id"].(string); strings.TrimSpace(pid) != "" {
					return svc.Get(ctx, pid)
				}
				ref, _ := args["name_or_ref"].(string)
				cands, err := svc.ResolveCandidates(ctx, ref)
				if err != nil {
					return nil, err
				}
				if len(cands) == 0 {
					return nil, errors.New("no project found")
				}
				if len(cands) == 1 && cands[0].Source == "registered" {
					return cands[0].Project, nil
				}
				return cands, nil
			},
		},
		{
			Name:        "project.run_checks",
			Description: "Run the project's configured verification checks (go, cargo, npm, pytest, make, etc.) and return pass/fail results.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				p, err := svc.Get(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				if len(p.Checks) == 0 {
					return map[string]any{"project_id": p.ID, "checks": []any{}, "message": "no checks configured"}, nil
				}
				// Return checks definition; actual execution is performed by the task runner / terminal.
				return map[string]any{"project_id": p.ID, "checks": p.Checks}, nil
			},
		},
		{
			Name:        "project.sync_status",
			Description: "Ensure local clone exists, fetch remote refs, inspect working tree, and pin HEAD commit SHA.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				p, st, err := svc.SyncStatus(ctx, args["project_id"].(string))
				return map[string]any{
					"project": p,
					"status":  st,
					"warning": errString(err),
				}, nil
			},
		},
		{
			Name:        "project.set_checks",
			Description: "Configure allowlisted deterministic verification checks (go, cargo, npm, pytest, make, etc.) for a project.",
			AccessLevel: domain.AccessPrepare,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"checks": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":            map[string]any{"type": "string"},
								"tool":            map[string]any{"type": "string"},
								"args":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"working_dir":     map[string]any{"type": "string"},
								"timeout_seconds": map[string]any{"type": "integer"},
								"required":        map[string]any{"type": "boolean"},
							},
							"required":             []string{"name", "tool", "required"},
							"additionalProperties": false,
						},
					},
				},
				"required": []string{"project_id", "checks"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				raw, err := json.Marshal(args["checks"])
				if err != nil {
					return nil, err
				}
				var defs []CheckDef
				if err := json.Unmarshal(raw, &defs); err != nil {
					return nil, err
				}
				pid := args["project_id"].(string)
				if err := svc.UpdateChecks(ctx, pid, defs); err != nil {
					return nil, err
				}
				return svc.Get(ctx, pid)
			},
		},
		{
			Name:        "project.fs_list",
			Description: "List files and directories inside a project (excludes .git and sensitive secret files).",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"subpath":    map[string]any{"type": "string"},
					"max_depth":  map[string]any{"type": "integer"},
				},
				"required": []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				root, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				sub, _ := args["subpath"].(string)
				if sub == "" {
					sub = "."
				}
				target, err := security.SafeJoin(root, sub)
				if err != nil {
					return nil, err
				}
				maxDepth := 3
				if md, ok := args["max_depth"].(float64); ok && md > 0 && md <= 6 {
					maxDepth = int(md)
				}
				var entries []string
				err = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil {
						return nil
					}
					rel, _ := filepath.Rel(root, p)
					if rel == "." {
						return nil
					}
					if security.IsSensitivePath(rel) || d.Name() == "node_modules" {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					relFromTarget, _ := filepath.Rel(target, p)
					depth := strings.Count(filepath.ToSlash(relFromTarget), "/") + 1
					if depth > maxDepth {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.IsDir() {
						entries = append(entries, filepath.ToSlash(rel)+"/")
					} else {
						entries = append(entries, filepath.ToSlash(rel))
					}
					if len(entries) >= 300 {
						return fs.SkipAll
					}
					return nil
				})
				return entries, err
			},
		},
		{
			Name:        "fs.read",
			Description: "Read a file inside a project with line numbers (read-only; sensitive files blocked).",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
					"start_line": map[string]any{"type": "integer"},
					"end_line":   map[string]any{"type": "integer"},
				},
				"required": []string{"project_id", "path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				root, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				rel := args["path"].(string)
				if security.IsSensitivePath(rel) {
					return nil, security.ErrSensitiveFile
				}
				full, err := security.SafeJoin(root, rel)
				if err != nil {
					return nil, err
				}
				realBase, err := filepath.EvalSymlinks(root)
				if err != nil {
					realBase = root
				}
				if realTarget, err := filepath.EvalSymlinks(full); err == nil {
					if realRel, relErr := filepath.Rel(realBase, realTarget); relErr != nil || security.IsSensitivePath(realRel) {
						return nil, security.ErrSensitiveFile
					}
					full = realTarget
				}
				rootFS, err := os.OpenRoot(realBase)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relFromBase, err := filepath.Rel(realBase, full)
				if err != nil {
					return nil, security.ErrPathTraversal
				}
				info, err := rootFS.Lstat(relFromBase)
				if err != nil {
					return nil, err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return nil, security.ErrPathTraversal
				}
				f, err := rootFS.Open(relFromBase)
				if err != nil {
					return nil, err
				}
				defer f.Close()

				start := 1
				if s, ok := args["start_line"].(float64); ok && s >= 1 {
					start = int(s)
				}
				end := start + 199
				if e, ok := args["end_line"].(float64); ok && e >= float64(start) {
					end = int(e)
					if end-start > 400 {
						end = start + 400
					}
				}

				scanner := bufio.NewScanner(f)
				scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
				var sb strings.Builder
				lineNo := 0
				for scanner.Scan() {
					lineNo++
					if lineNo < start {
						continue
					}
					if lineNo > end {
						break
					}
					fmt.Fprintf(&sb, "%d: %s\n", lineNo, scanner.Text())
				}
				return sb.String(), scanner.Err()
			},
		},
		{
			Name:        "fs.search",
			Description: "Search text across non-sensitive project files (returns file:line:snippet).",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"query":      map[string]any{"type": "string"},
					"subpath":    map[string]any{"type": "string"},
				},
				"required": []string{"project_id", "query"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				root, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				sub, _ := args["subpath"].(string)
				if sub == "" {
					sub = "."
				}
				target, err := security.SafeJoin(root, sub)
				if err != nil {
					return nil, err
				}
				needle := strings.ToLower(args["query"].(string))
				var matches []string
				_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
					if walkErr != nil || ctx.Err() != nil {
						return nil
					}
					rel, _ := filepath.Rel(root, p)
					if security.IsSensitivePath(rel) || d.Name() == "node_modules" {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.Type()&fs.ModeSymlink != 0 {
						return nil
					}
					if d.IsDir() {
						return nil
					}
					info, err := d.Info()
					if err != nil || info.Size() > 1024*1024 {
						return nil
					}
					f, err := os.Open(p)
					if err != nil {
						return nil
					}
					defer f.Close()
					sc := bufio.NewScanner(f)
					lineNo := 0
					for sc.Scan() {
						lineNo++
						txt := sc.Text()
						if strings.Contains(strings.ToLower(txt), needle) {
							matches = append(matches, fmt.Sprintf("%s:%d:%s", filepath.ToSlash(rel), lineNo, strings.TrimSpace(txt)))
							if len(matches) >= 80 {
								return fs.SkipAll
							}
						}
					}
					return nil
				})
				return matches, nil
			},
		},
		{
			Name:        "fs.metadata",
			Description: "Inspect file or directory metadata inside a project.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"path":       map[string]any{"type": "string"},
				},
				"required": []string{"project_id", "path"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				root, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				rel := args["path"].(string)
				if security.IsSensitivePath(rel) {
					return nil, security.ErrSensitiveFile
				}
				full, err := security.SafeJoin(root, rel)
				if err != nil {
					return nil, err
				}
				realBase, err := filepath.EvalSymlinks(root)
				if err != nil {
					realBase = root
				}
				if realTarget, err := filepath.EvalSymlinks(full); err == nil {
					if realRel, relErr := filepath.Rel(realBase, realTarget); relErr != nil || security.IsSensitivePath(realRel) {
						return nil, security.ErrSensitiveFile
					}
					full = realTarget
				}
				rootFS, err := os.OpenRoot(realBase)
				if err != nil {
					return nil, err
				}
				defer rootFS.Close()
				relFromBase, err := filepath.Rel(realBase, full)
				if err != nil {
					return nil, security.ErrPathTraversal
				}
				info, err := rootFS.Stat(relFromBase)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"path":     rel,
					"is_dir":   info.IsDir(),
					"size":     info.Size(),
					"modified": info.ModTime().UTC().Format(time.RFC3339),
				}, nil
			},
		},
		{
			Name:        "git.status",
			Description: "Inspect git status, HEAD SHA, branch, and dirty files for a project.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				return gitClient.Status(ctx, dir)
			},
		},
		{
			Name:        "git.fetch",
			Description: "Fetch remote refs for a project without changing working tree.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				if err := gitClient.Fetch(ctx, dir); err != nil {
					return nil, err
				}
				return "fetched", nil
			},
		},
		{
			Name:        "git.log",
			Description: "Inspect recent git commits for a project.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"ref":        map[string]any{"type": "string"},
					"limit":      map[string]any{"type": "integer"},
				},
				"required": []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				ref, _ := args["ref"].(string)
				limit := 20
				if l, ok := args["limit"].(float64); ok && l > 0 {
					limit = int(l)
				}
				return gitClient.Log(ctx, dir, ref, limit)
			},
		},
		{
			Name:        "git.diff",
			Description: "Show git diff in working tree or between refs.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"base_ref":   map[string]any{"type": "string"},
					"target_ref": map[string]any{"type": "string"},
				},
				"required": []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				b, _ := args["base_ref"].(string)
				t, _ := args["target_ref"].(string)
				return gitClient.Diff(ctx, dir, b, t)
			},
		},
		{
			Name:        "git.show",
			Description: "Show a git commit or object by revision.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": map[string]any{"type": "string"},
					"rev":        map[string]any{"type": "string"},
				},
				"required": []string{"project_id", "rev"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				return gitClient.Show(ctx, dir, args["rev"].(string))
			},
		},
		{
			Name:        "git.branches",
			Description: "List branches and detected default branch.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": map[string]any{"type": "string"}},
				"required":   []string{"project_id"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				dir, err := resolveRepoDir(ctx, args["project_id"].(string))
				if err != nil {
					return nil, err
				}
				branches, def, err := gitClient.Branches(ctx, dir)
				if err != nil {
					return nil, err
				}
				return map[string]any{"default_branch": def, "branches": branches}, nil
			},
		},
		{
			Name:        "github.list_repositories",
			Description: "List accessible GitHub repositories for the configured user.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"page": map[string]any{"type": "integer"}},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				page := 1
				if p, ok := args["page"].(float64); ok && p > 0 {
					page = int(p)
				}
				return ghClient.ListRepositories(ctx, page, 30)
			},
		},
		{
			Name:        "github.search_repositories",
			Description: "Search GitHub repositories.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"query": map[string]any{"type": "string"}},
				"required":   []string{"query"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return ghClient.SearchRepositories(ctx, args["query"].(string), 20)
			},
		},
		{
			Name:        "github.repository_info",
			Description: "Get GitHub repository metadata including stable numeric ID and default branch.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"owner_repo": map[string]any{"type": "string"}},
				"required":   []string{"owner_repo"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return ghClient.RepositoryInfo(ctx, args["owner_repo"].(string))
			},
		},
		{
			Name:        "github.list_branches",
			Description: "List branches in a GitHub repository.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"owner_repo": map[string]any{"type": "string"}},
				"required":   []string{"owner_repo"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return ghClient.ListBranches(ctx, args["owner_repo"].(string))
			},
		},
		{
			Name:        "github.list_pull_requests",
			Description: "List pull requests in a GitHub repository.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"owner_repo": map[string]any{"type": "string"},
					"state":      map[string]any{"type": "string", "enum": []string{"open", "closed", "all"}},
				},
				"required": []string{"owner_repo"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				st, _ := args["state"].(string)
				return ghClient.ListPullRequests(ctx, args["owner_repo"].(string), st)
			},
		},
		{
			Name:        "github.pull_request_info",
			Description: "Get detailed pull request metadata.",
			AccessLevel: domain.AccessRead,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"owner_repo": map[string]any{"type": "string"},
					"number":     map[string]any{"type": "integer"},
				},
				"required": []string{"owner_repo", "number"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return ghClient.PullRequestInfo(ctx, args["owner_repo"].(string), int(args["number"].(float64)))
			},
		},
		{
			Name:        "github.create_pull_request",
			Description: "Create a GitHub pull request (PUBLISH: requires explicit user approval).",
			AccessLevel: domain.AccessPublish,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"owner_repo": map[string]any{"type": "string"},
					"title":      map[string]any{"type": "string"},
					"head":       map[string]any{"type": "string"},
					"base":       map[string]any{"type": "string"},
					"body":       map[string]any{"type": "string"},
				},
				"required": []string{"owner_repo", "title", "head", "base"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				body, _ := args["body"].(string)
				return ghClient.CreatePullRequest(ctx, args["owner_repo"].(string), args["title"].(string), args["head"].(string), args["base"].(string), body)
			},
		},
		{
			Name:        "github.create_repository",
			Description: "Create a GitHub repository (PUBLISH: requires explicit user approval).",
			AccessLevel: domain.AccessPublish,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":        map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"private":     map[string]any{"type": "boolean"},
				},
				"required": []string{"name"},
			},
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				desc, _ := args["description"].(string)
				priv := true
				if p, ok := args["private"].(bool); ok {
					priv = p
				}
				return ghClient.CreateRepository(ctx, args["name"].(string), desc, priv)
			},
		},
	}

	for _, t := range list {
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
