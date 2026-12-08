package projects

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	contextbuilder "github.com/AVP-Dev/akes/internal/context"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrProjectNotFound = errors.New("project not found")
	slugUnsafeRe       = regexp.MustCompile(`[^a-z0-9-]+`)
)

// Project represents a managed local or GitHub-backed software project.
type Project struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Slug           string     `json:"slug"`
	Description    string     `json:"description"`
	GitHubRepoID   int64      `json:"github_repo_id,omitempty"`
	GitHubFullName string     `json:"github_full_name,omitempty"`
	RemoteURL      string     `json:"remote_url,omitempty"`
	LocalPath      string     `json:"local_path,omitempty"`
	WorkspaceArea  string     `json:"workspace_area,omitempty"`
	DefaultBranch  string     `json:"default_branch"`
	WorkingBranch  string     `json:"working_branch,omitempty"`
	RulesMD        string     `json:"rules_md,omitempty"`
	PreferredAgent string     `json:"preferred_agent,omitempty"`
	Checks         []CheckDef `json:"checks,omitempty"`
	LastSyncSHA    string     `json:"last_sync_sha,omitempty"`
	LastSyncStatus string     `json:"last_sync_status"`
	CreatedAt      string     `json:"created_at"`
	UpdatedAt      string     `json:"updated_at"`
}

// RegisterInput configures a new project registration.
type RegisterInput struct {
	Name           string
	Description    string
	GitHubRepoID   int64
	GitHubFullName string
	RemoteURL      string
	LocalPath      string
	DefaultBranch  string
	WorkingBranch  string
	RulesMD        string
	PreferredAgent string
	Checks         []CheckDef
	InitLocalDir   bool
}

// Service manages projects, repository sync, and read-only context lookup.
type Service struct {
	store              *storage.Store
	git                *git.Client
	gh                 *github.Client
	repoDir            string
	restrictLocalPaths bool
	allowedRoots       []string
	policyFn           func() *policy.Service
	storageQuotaFn     func(ctx context.Context, userID string) error
	// tokenFn resolves the current user's GitHub token for private-remote fetch/clone
	// (empty for anonymous access on public repositories). Optional.
	tokenFn TokenProvider
}

// NewService constructs a Project Service.
func NewService(store *storage.Store, gitClient *git.Client, ghClient *github.Client, repositoriesDir string) *Service {
	return &Service{
		store:   store,
		git:     gitClient,
		gh:      ghClient,
		repoDir: repositoriesDir,
	}
}

// SetRestrictLocalPath enforces that project local_path values stay strictly within repositories/<user_id>.
func (s *Service) SetRestrictLocalPath(restrict bool) {
	s.restrictLocalPaths = restrict
}

// SetAllowedRoots configures additional host directories permitted for project registration.
func (s *Service) SetAllowedRoots(roots []string) {
	cleaned := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if strings.HasPrefix(r, "~/") || r == "~" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				if r == "~" {
					r = home
				} else {
					r = filepath.Join(home, r[2:])
				}
			}
		}
		if abs, err := filepath.Abs(r); err == nil {
			if real, rErr := filepath.EvalSymlinks(abs); rErr == nil {
				abs = real
			}
			// Never allow filesystem root "/" as an allowed root.
			if abs != string(filepath.Separator) {
				cleaned = append(cleaned, abs)
			}
		}
	}
	s.allowedRoots = cleaned
}

// ValidateUserLocalPath verifies that rawPath resides inside the authenticated user's repository directory.
func (s *Service) ValidateUserLocalPath(ctx context.Context, rawPath string) (string, error) {
	return s.validateUserLocalPath(ctx, domain.UserIDFromContext(ctx), rawPath)
}

// SetStorageQuotaCheck registers a callback enforcing per-user storage limits before creating/cloning repositories.
func (s *Service) SetStorageQuotaCheck(fn func(ctx context.Context, userID string) error) {
	s.storageQuotaFn = fn
}

func (s *Service) SetPolicyResolver(fn func() *policy.Service) { s.policyFn = fn }

func (s *Service) policyService() *policy.Service {
	if s == nil || s.policyFn == nil {
		return nil
	}
	return s.policyFn()
}

func (s *Service) validateUserLocalPath(ctx context.Context, userID, rawPath string) (string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if !s.restrictLocalPaths || rawPath == "" {
		return rawPath, nil
	}
	if userID == "" || s.repoDir == "" {
		return "", errors.New("authenticated user and repository root required")
	}
	userRoot := filepath.Join(s.repoDir, userID)
	absRoot, err := filepath.Abs(userRoot)
	if err != nil {
		return "", err
	}
	absRoot = filepath.Clean(absRoot)
	if canon, cErr := policy.CanonicalizePath(absRoot, policy.PathMayCreate); cErr == nil {
		absRoot = canon
	} else if realRoot, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
		absRoot = filepath.Clean(realRoot)
	}
	pol := s.policyService()
	if pol != nil {
		// Build candidate path.
		candidate := rawPath
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(absRoot, candidate)
		}
		roots := []string{absRoot}
		for _, ar := range s.allowedRoots {
			ar = strings.TrimSpace(ar)
			if ar == "" {
				continue
			}
			if canon, cErr := policy.CanonicalizePath(ar, policy.PathMayCreate); cErr == nil {
				roots = append(roots, canon)
			} else if abs, aErr := filepath.Abs(ar); aErr == nil {
				if real, rErr := filepath.EvalSymlinks(abs); rErr == nil {
					abs = real
				}
				roots = append(roots, filepath.Clean(abs))
			} else {
				roots = append(roots, ar)
			}
		}
		dec := pol.EvaluatePath(ctx, policy.Request{
			Impact:         policy.ImpactAdditive,
			Operation:      "projects.validate_local_path",
			Path:           candidate,
			PathKind:       policy.PathMayCreate,
			WorkspaceRoots: roots,
			UserID:         userID,
		})
		if !dec.Allowed {
			return "", policy.DeniedError(dec)
		}
		// Still require it to be inside user repo root or explicit allowed roots for project registration.
		if isWithinPath(absRoot, dec.CanonicalPath) {
			rel, relErr := filepath.Rel(absRoot, dec.CanonicalPath)
			if relErr != nil {
				return "", relErr
			}
			return security.SafeJoin(absRoot, rel)
		}
		for _, ar := range roots[1:] {
			if isWithinPath(ar, dec.CanonicalPath) {
				rel, relErr := filepath.Rel(ar, dec.CanonicalPath)
				if relErr != nil {
					return "", relErr
				}
				return security.SafeJoin(ar, rel)
			}
		}
		// Policy may allow by trusted root; accept canonical path if it is within any trusted root.
		for _, tr := range pol.Evaluator().TrustedRoots() {
			if isWithinPath(tr, dec.CanonicalPath) {
				return dec.CanonicalPath, nil
			}
		}
		return "", fmt.Errorf("ACCESS_DENIED: project local_path must be inside user repository root, allowed_project_roots, or trusted_roots. mode=%s impact=%s path=%q rule=projects.path_boundary. What to do: choose a path under %s or add the parent to trusted_roots/allowed_project_roots.", pol.Evaluator().Mode(), policy.ImpactAdditive, dec.CanonicalPath, absRoot)
	}

	if filepath.IsAbs(rawPath) {
		absTarget, err := filepath.Abs(rawPath)
		if err != nil {
			return "", security.ErrPathTraversal
		}
		if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
			absTarget = realTarget
		} else if realParent, pErr := filepath.EvalSymlinks(filepath.Dir(absTarget)); pErr == nil {
			absTarget = filepath.Join(realParent, filepath.Base(absTarget))
		}
		rel, err := filepath.Rel(absRoot, absTarget)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return security.SafeJoin(absRoot, rel)
		}
		for _, ar := range s.allowedRoots {
			if relA, errA := filepath.Rel(ar, absTarget); errA == nil && relA != ".." && !strings.HasPrefix(relA, ".."+string(filepath.Separator)) {
				return security.SafeJoin(ar, relA)
			}
		}
		return "", fmt.Errorf("ACCESS_DENIED: project local_path is outside allowed_project_roots/user repository root. mode=legacy impact=additive path=%q rule=projects.path_boundary. What to do: use a path under %s or add the parent directory in Settings -> allowed_project_roots.", absTarget, absRoot)
	}
	return security.SafeJoin(absRoot, rawPath)
}

func isWithinPath(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// SetTokenProvider installs the per-user GitHub token resolver used for private-remote
// fetch/clone (empty token = anonymous access).
func (s *Service) SetTokenProvider(fn TokenProvider) {
	s.tokenFn = fn
}

func (s *Service) tokenFor(ctx context.Context) string {
	if s.tokenFn == nil {
		return ""
	}
	return s.tokenFn(ctx)
}

// Register persists a new local, draft, or GitHub-linked project.
func (s *Service) Register(ctx context.Context, in RegisterInput) (Project, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" && in.GitHubFullName != "" {
		parts := strings.Split(in.GitHubFullName, "/")
		name = parts[len(parts)-1]
	}
	if name == "" {
		return Project{}, errors.New("project name is required")
	}

	slug := makeSlug(name)
	// If project with same GitHubRepoID or slug already exists, return it instead of failing.
	if in.GitHubRepoID > 0 {
		if existing, err := s.FindByGitHubRepoID(ctx, in.GitHubRepoID); err == nil {
			return existing, nil
		}
	}
	if existing, err := s.Find(ctx, slug); err == nil {
		return existing, nil
	}

	userID := domain.UserIDFromContext(ctx)
	localPath, err := s.validateUserLocalPath(ctx, userID, in.LocalPath)
	if err != nil {
		return Project{}, err
	}
	if localPath == "" && s.repoDir != "" && (in.RemoteURL != "" || in.InitLocalDir) {
		baseDir := s.repoDir
		if userID != "" {
			baseDir = filepath.Join(s.repoDir, userID)
		}
		localPath = filepath.Join(baseDir, slug)
	}
	if in.InitLocalDir && localPath != "" {
		if s.storageQuotaFn != nil && userID != "" {
			if qErr := s.storageQuotaFn(ctx, userID); qErr != nil {
				return Project{}, qErr
			}
		}
		if err := os.MkdirAll(localPath, 0o750); err != nil {
			return Project{}, err
		}
	}

	defBranch := strings.TrimSpace(in.DefaultBranch)
	if defBranch == "" && localPath != "" {
		if _, detBranch, err := s.git.Branches(ctx, localPath); err == nil && detBranch != "" {
			defBranch = detBranch
		}
	}
	if defBranch == "" {
		defBranch = "main"
	}

	if len(in.Checks) > 0 {
		if err := ValidateCheckDefs(in.Checks); err != nil {
			return Project{}, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	p := Project{
		ID:             domain.NewID("proj"),
		Name:           name,
		Slug:           slug,
		Description:    strings.TrimSpace(in.Description),
		GitHubRepoID:   in.GitHubRepoID,
		GitHubFullName: strings.TrimSpace(in.GitHubFullName),
		RemoteURL:      strings.TrimSpace(in.RemoteURL),
		LocalPath:      localPath,
		DefaultBranch:  defBranch,
		WorkingBranch:  strings.TrimSpace(in.WorkingBranch),
		RulesMD:        strings.TrimSpace(in.RulesMD),
		PreferredAgent: strings.TrimSpace(in.PreferredAgent),
		Checks:         in.Checks,
		LastSyncStatus: "registered",
		WorkspaceArea:  s.workspaceArea(ctx, localPath),
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	checksJSON, _ := json.Marshal(p.Checks)
	if len(p.Checks) == 0 {
		checksJSON = []byte("[]")
	}

	_, err = s.store.DB().ExecContext(ctx, `
		INSERT INTO projects(id, user_id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, userID, p.Name, p.Slug, p.Description, p.GitHubRepoID, p.GitHubFullName, p.RemoteURL, p.LocalPath, p.DefaultBranch, p.WorkingBranch, p.RulesMD, p.PreferredAgent, string(checksJSON), p.LastSyncSHA, p.LastSyncStatus, p.CreatedAt, p.UpdatedAt,
	)
	if err != nil {
		return Project{}, err
	}
	s.store.RecordAudit(ctx, "project", "register", "system", "project", p.ID, "ok", map[string]any{"name": p.Name, "github_repo_id": p.GitHubRepoID})
	return p, nil
}

// RegisterFromGitHub fetches authoritative repository metadata (including stable numeric repo ID) and registers it.
func (s *Service) RegisterFromGitHub(ctx context.Context, ownerRepo string) (Project, error) {
	if s.gh == nil {
		return Project{}, errors.New("GitHub client not configured")
	}
	repo, err := s.gh.RepositoryInfo(ctx, ownerRepo)
	if err != nil {
		return Project{}, err
	}
	return s.Register(ctx, RegisterInput{
		Name:           repo.Name,
		Description:    repo.Description,
		GitHubRepoID:   repo.ID,
		GitHubFullName: repo.FullName,
		RemoteURL:      repo.CloneURL,
		DefaultBranch:  repo.DefaultBranch,
	})
}

// UpdateChecks validates and persists deterministic verification checks for projectID.
func (s *Service) UpdateChecks(ctx context.Context, projectID string, checks []CheckDef) error {
	if err := ValidateCheckDefs(checks); err != nil {
		return err
	}
	b, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	if len(checks) == 0 {
		b = []byte("[]")
	}
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.store.DB().ExecContext(ctx, `UPDATE projects SET checks_json = ?, updated_at = ? WHERE id = ? AND user_id = ?`, string(b), now, projectID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrProjectNotFound
	}
	return nil
}

// UpdateConfig persists preferred_agent and deterministic verification checks for projectID.
func (s *Service) UpdateConfig(ctx context.Context, projectID, preferredAgent string, checks []CheckDef) error {
	if err := ValidateCheckDefs(checks); err != nil {
		return err
	}
	b, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	if len(checks) == 0 {
		b = []byte("[]")
	}
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.store.DB().ExecContext(ctx, `UPDATE projects SET preferred_agent = ?, checks_json = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		strings.TrimSpace(preferredAgent), string(b), now, projectID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrProjectNotFound
	}
	return nil
}

// List returns registered projects ordered by updated_at desc.
func (s *Service) List(ctx context.Context, query string) ([]Project, error) {
	userID := domain.UserIDFromContext(ctx)
	q := strings.TrimSpace(query)
	var rows *sql.Rows
	var err error
	if q == "" {
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at
			FROM projects WHERE user_id = ? ORDER BY updated_at DESC`, userID)
	} else {
		like := "%" + strings.ToLower(q) + "%"
		rows, err = s.store.DB().QueryContext(ctx, `
			SELECT id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at
			FROM projects WHERE user_id = ? AND (LOWER(name) LIKE ? OR LOWER(slug) LIKE ? OR LOWER(github_full_name) LIKE ?) ORDER BY updated_at DESC`, userID, like, like, like)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		var chkJ string
		if err := rows.Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.GitHubRepoID, &p.GitHubFullName, &p.RemoteURL, &p.LocalPath, &p.DefaultBranch, &p.WorkingBranch, &p.RulesMD, &p.PreferredAgent, &chkJ, &p.LastSyncSHA, &p.LastSyncStatus, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(chkJ), &p.Checks)
		p.WorkspaceArea = s.workspaceArea(ctx, p.LocalPath)
		out = append(out, p)
	}
	return out, rows.Err()
}

// workspaceArea derives a display group from a project path under the user's
// repository root. A root-level project remains in General; nested projects use
// their first directory component as the area. Paths outside that root are Other.
func (s *Service) workspaceArea(ctx context.Context, localPath string) string {
	const general = "General"
	const other = "Other"
	userID := domain.UserIDFromContext(ctx)
	if userID == "" || s.repoDir == "" || strings.TrimSpace(localPath) == "" {
		return other
	}
	root, err := filepath.Abs(filepath.Join(s.repoDir, userID))
	if err != nil {
		return other
	}
	projectPath, err := filepath.Abs(localPath)
	if err != nil {
		return other
	}
	rel, err := filepath.Rel(root, projectPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return other
	}
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	if len(parts) < 2 || parts[0] == "." {
		return general
	}
	return parts[0]
}

// ListWorkspaceAreas returns first-level directories in the authenticated user's repository root.
func (s *Service) ListWorkspaceAreas(ctx context.Context) ([]WorkspaceArea, error) {
	root, err := s.userRepositoryRoot(ctx)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return []WorkspaceArea{}, nil
	}
	if err != nil {
		return nil, err
	}
	projects, err := s.List(ctx, "")
	if err != nil {
		return nil, err
	}
	projectDirs := make(map[string]struct{})
	for _, project := range projects {
		if project.LocalPath == "" {
			continue
		}
		absPath, absErr := filepath.Abs(project.LocalPath)
		if absErr == nil && filepath.Dir(absPath) == root {
			projectDirs[filepath.Base(absPath)] = struct{}{}
		}
	}
	areas := make([]WorkspaceArea, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if _, isProject := projectDirs[entry.Name()]; isProject {
			continue
		}
		areas = append(areas, WorkspaceArea{Name: entry.Name(), Path: filepath.Join(root, entry.Name())})
	}
	return areas, nil
}

// WorkspaceArea is a filesystem-backed project grouping, not a separate database entity.
type WorkspaceArea struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (s *Service) userRepositoryRoot(ctx context.Context) (string, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return "", errors.New("authenticated user required")
	}
	if s.repoDir == "" {
		return "", errors.New("no repository root configured")
	}
	root := filepath.Join(s.repoDir, userID)
	validated, err := s.ValidateUserLocalPath(ctx, root)
	if err != nil {
		return "", err
	}
	return validated, nil
}

// CreateWorkspaceArea creates a single named directory under the user's repository root.
func (s *Service) CreateWorkspaceArea(ctx context.Context, name string) (WorkspaceArea, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || filepath.IsAbs(name) || strings.ContainsAny(name, `/\\`) || strings.HasPrefix(name, ".") {
		return WorkspaceArea{}, errors.New("area name must be a single safe directory name")
	}
	root, err := s.userRepositoryRoot(ctx)
	if err != nil {
		return WorkspaceArea{}, err
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return WorkspaceArea{}, err
	}
	target := filepath.Join(root, name)
	validated, err := s.ValidateUserLocalPath(ctx, target)
	if err != nil {
		return WorkspaceArea{}, err
	}
	if err := os.Mkdir(validated, 0o750); err != nil {
		return WorkspaceArea{}, err
	}
	return WorkspaceArea{Name: name, Path: validated}, nil
}

// Get fetches a project by exact ID scoped to the current user.
func (s *Service) Get(ctx context.Context, id string) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	var p Project
	var chkJ string
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at
		FROM projects WHERE id = ? AND user_id = ?`, id, userID,
	).Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.GitHubRepoID, &p.GitHubFullName, &p.RemoteURL, &p.LocalPath, &p.DefaultBranch, &p.WorkingBranch, &p.RulesMD, &p.PreferredAgent, &chkJ, &p.LastSyncSHA, &p.LastSyncStatus, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrProjectNotFound
	}
	_ = json.Unmarshal([]byte(chkJ), &p.Checks)
	p.WorkspaceArea = s.workspaceArea(ctx, p.LocalPath)
	return p, err
}

// Find finds a project by ID, slug, name, or GitHub full_name scoped to the current user.
func (s *Service) Find(ctx context.Context, ref string) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	ref = strings.TrimSpace(ref)
	var p Project
	var chkJ string
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at
		FROM projects WHERE user_id = ? AND (id = ? OR slug = ? OR LOWER(name) = LOWER(?) OR LOWER(github_full_name) = LOWER(?)) LIMIT 1`,
		userID, ref, ref, ref, ref,
	).Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.GitHubRepoID, &p.GitHubFullName, &p.RemoteURL, &p.LocalPath, &p.DefaultBranch, &p.WorkingBranch, &p.RulesMD, &p.PreferredAgent, &chkJ, &p.LastSyncSHA, &p.LastSyncStatus, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrProjectNotFound
	}
	_ = json.Unmarshal([]byte(chkJ), &p.Checks)
	p.WorkspaceArea = s.workspaceArea(ctx, p.LocalPath)
	return p, err
}

func (s *Service) FindByGitHubRepoID(ctx context.Context, repoID int64) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	var p Project
	var chkJ string
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, name, slug, description, github_repo_id, github_full_name, remote_url, local_path, default_branch, working_branch, rules_md, preferred_agent, checks_json, last_sync_sha, last_sync_status, created_at, updated_at
		FROM projects WHERE user_id = ? AND github_repo_id = ? LIMIT 1`, userID, repoID,
	).Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.GitHubRepoID, &p.GitHubFullName, &p.RemoteURL, &p.LocalPath, &p.DefaultBranch, &p.WorkingBranch, &p.RulesMD, &p.PreferredAgent, &chkJ, &p.LastSyncSHA, &p.LastSyncStatus, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, ErrProjectNotFound
	}
	_ = json.Unmarshal([]byte(chkJ), &p.Checks)
	p.WorkspaceArea = s.workspaceArea(ctx, p.LocalPath)
	return p, err
}

// SyncStatus ensures a local clone exists (if remote_url is set), fetches remote refs,
// inspects dirty/diverged/conflict state, and pins last_sync_sha.
func (s *Service) SyncStatus(ctx context.Context, projectID string) (Project, git.RepoStatus, error) {
	p, err := s.Get(ctx, projectID)
	if err != nil {
		return Project{}, git.RepoStatus{}, err
	}
	if p.LocalPath == "" {
		return p, git.RepoStatus{}, errors.New("project has no local_path configured")
	}
	if _, vErr := s.validateUserLocalPath(ctx, domain.UserIDFromContext(ctx), p.LocalPath); vErr != nil {
		return p, git.RepoStatus{}, vErr
	}

	if _, statErr := os.Stat(p.LocalPath); errors.Is(statErr, os.ErrNotExist) {
		if p.RemoteURL == "" {
			return p, git.RepoStatus{}, fmt.Errorf("local path %s does not exist and no remote_url is configured", p.LocalPath)
		}
		if s.storageQuotaFn != nil {
			if uid := domain.UserIDFromContext(ctx); uid != "" {
				if qErr := s.storageQuotaFn(ctx, uid); qErr != nil {
					return p, git.RepoStatus{}, qErr
				}
			}
		}
		if err := os.MkdirAll(filepath.Dir(p.LocalPath), 0o750); err != nil {
			return p, git.RepoStatus{}, err
		}
		if err := s.git.CloneWithToken(ctx, p.RemoteURL, p.LocalPath, s.tokenFor(ctx)); err != nil {
			if git.IsLocalPath(p.RemoteURL) {
				// Server-local mirror source: allow the file transport explicitly.
				err = s.git.CloneWithTokenAllowLocal(ctx, p.RemoteURL, p.LocalPath, s.tokenFor(ctx))
			}
			if err != nil {
				return p, git.RepoStatus{}, err
			}
		}
	}

	var st git.RepoStatus
	syncErr := s.git.FetchWithToken(ctx, p.LocalPath, s.tokenFor(ctx))
	if syncErr == nil {
		st, syncErr = s.git.SyncSafe(ctx, p.LocalPath)
	}
	statusLabel := "clean"
	if syncErr != nil {
		statusLabel = syncErr.Error()
	} else if st.Behind > 0 && st.Ahead == 0 {
		statusLabel = fmt.Sprintf("behind (%d)", st.Behind)
	} else if st.Ahead > 0 && st.Behind == 0 {
		statusLabel = fmt.Sprintf("ahead (%d)", st.Ahead)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if st.HeadSHA != "" {
		p.LastSyncSHA = st.HeadSHA
	}
	if st.Branch != "" && p.DefaultBranch == "" {
		p.DefaultBranch = st.Branch
	}
	p.LastSyncStatus = statusLabel
	p.UpdatedAt = now
	userID := domain.UserIDFromContext(ctx)
	_, _ = s.store.DB().ExecContext(ctx,
		`UPDATE projects SET last_sync_sha = ?, last_sync_status = ?, default_branch = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		p.LastSyncSHA, p.LastSyncStatus, p.DefaultBranch, p.UpdatedAt, p.ID, userID,
	)
	return p, st, syncErr
}

const maxProjectRulesBytes = 8192

// EffectiveRules returns the explicit SQLite project rules if set, or safely reads
// AGENTS.md from LocalPath inside its root boundary (capped at 8 KiB) when empty.
func (s *Service) EffectiveRules(p Project) string {
	if trimmed := strings.TrimSpace(p.RulesMD); trimmed != "" {
		return p.RulesMD
	}
	if strings.TrimSpace(p.LocalPath) == "" {
		return ""
	}
	f, err := os.OpenInRoot(p.LocalPath, "AGENTS.md")
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxProjectRulesBytes))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// ProjectCandidate describes a candidate project found during resolution, tagged
// with its discovery source so the caller can decide whether to activate or clone.
type ProjectCandidate struct {
	Source         string  `json:"source"` // registered | local | github
	Project        Project `json:"project,omitempty"`
	LocalPath      string  `json:"local_path,omitempty"`
	GitHubFullName string  `json:"github_full_name,omitempty"`
	CloneURL       string  `json:"clone_url,omitempty"`
	CloneAvailable bool    `json:"clone_available,omitempty"`
}

// ResolveCandidates searches registered projects, then local filesystem roots, then
// GitHub for a project matching nameOrRef. It never clones or mutates state.
func (s *Service) ResolveCandidates(ctx context.Context, nameOrRef string) ([]ProjectCandidate, error) {
	nameOrRef = strings.TrimSpace(nameOrRef)
	if nameOrRef == "" {
		return nil, errors.New("name_or_ref is required")
	}

	var out []ProjectCandidate

	// 1. Registered projects.
	if ps, err := s.List(ctx, nameOrRef); err == nil {
		for _, p := range ps {
			out = append(out, ProjectCandidate{Source: "registered", Project: p, LocalPath: p.LocalPath, GitHubFullName: p.GitHubFullName})
		}
	}
	// Also try exact Find (covers slug/name/full_name).
	if p, err := s.Find(ctx, nameOrRef); err == nil {
		// Dedup by ID.
		found := false
		for _, c := range out {
			if c.Project.ID == p.ID {
				found = true
				break
			}
		}
		if !found {
			out = append(out, ProjectCandidate{Source: "registered", Project: p, LocalPath: p.LocalPath, GitHubFullName: p.GitHubFullName})
		}
	}

	if len(out) > 0 {
		return out, nil
	}

	// 2. Local filesystem: walk trusted roots + user repo dir for a matching directory basename.
	userID := domain.UserIDFromContext(ctx)
	roots := []string{}
	if s.repoDir != "" && userID != "" {
		roots = append(roots, filepath.Join(s.repoDir, userID))
	}
	if s.policyFn != nil {
		if pol := s.policyFn(); pol != nil {
			roots = append(roots, pol.Evaluator().TrustedRoots()...)
		}
	}
	roots = append(roots, s.allowedRoots...)
	seenDirs := map[string]bool{}
	lowerName := strings.ToLower(nameOrRef)
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if real, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
			absRoot = real
		}
		_ = filepath.WalkDir(absRoot, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				return nil
			}
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if strings.ToLower(d.Name()) == lowerName {
				if seenDirs[p] {
					return filepath.SkipDir
				}
				seenDirs[p] = true
				// Must contain .git or be a directory we can register.
				out = append(out, ProjectCandidate{Source: "local", LocalPath: p})
				return filepath.SkipDir
			}
			// Limit depth to avoid huge walks.
			rel, _ := filepath.Rel(absRoot, p)
			if rel != "." && strings.Count(filepath.ToSlash(rel), "/") >= 4 {
				return filepath.SkipDir
			}
			return nil
		})
	}

	if len(out) > 0 {
		return out, nil
	}

	// 3. GitHub search (if client available).
	if s.gh != nil {
		repos, err := s.gh.SearchRepositories(ctx, nameOrRef, 10)
		if err == nil {
			for _, r := range repos {
				out = append(out, ProjectCandidate{
					Source:         "github",
					GitHubFullName: r.FullName,
					CloneURL:       r.CloneURL,
					CloneAvailable: true,
				})
			}
		}
	}

	return out, nil
}

// CreateProjectFolder creates a new project directory (optionally git-initialized) in
// parentPath and registers it. parentPath defaults to the user's repository root.
func (s *Service) CreateProjectFolder(ctx context.Context, name, parentPath string, gitInit bool) (Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Project{}, errors.New("project name is required")
	}
	userID := domain.UserIDFromContext(ctx)
	if parentPath == "" {
		if s.repoDir == "" {
			return Project{}, errors.New("no repository root configured")
		}
		parentPath = s.repoDir
		if userID != "" {
			parentPath = filepath.Join(s.repoDir, userID)
		}
	}
	parentPath, err := s.ValidateUserLocalPath(ctx, parentPath)
	if err != nil {
		return Project{}, err
	}
	if err := os.MkdirAll(parentPath, 0o750); err != nil {
		return Project{}, err
	}
	target := filepath.Join(parentPath, makeSlug(name))
	if _, err := os.Stat(target); err == nil {
		return Project{}, fmt.Errorf("target directory already exists: %s", target)
	}
	if err := os.MkdirAll(target, 0o750); err != nil {
		return Project{}, err
	}
	if gitInit {
		// Best-effort git init; non-fatal if git missing.
		_ = runGitInit(ctx, target)
	}
	return s.Register(ctx, RegisterInput{
		Name:         name,
		LocalPath:    target,
		InitLocalDir: false,
	})
}

// CloneProject clones remoteURL into targetDir, validates the target against the access policy,
// registers the resulting project, and returns it. The clone runs with the user's token when the
// remote is a GitHub URL; server-local mirror sources use the explicit file transport fallback.
func (s *Service) CloneProject(ctx context.Context, remoteURL, targetDir, name string) (Project, error) {
	remoteURL = strings.TrimSpace(remoteURL)
	if remoteURL == "" {
		return Project{}, errors.New("remote_url is required")
	}
	if strings.HasPrefix(remoteURL, "-") {
		return Project{}, errors.New("invalid remote_url")
	}
	userID := domain.UserIDFromContext(ctx)
	target := strings.TrimSpace(targetDir)
	if target == "" {
		if s.repoDir == "" {
			return Project{}, errors.New("no repository root configured; specify target_dir")
		}
		base := s.repoDir
		if userID != "" {
			base = filepath.Join(s.repoDir, userID)
		}
		leaf := strings.TrimSuffix(filepath.Base(strings.TrimSuffix(remoteURL, ".git")), ".git")
		if leaf == "" || leaf == "." {
			leaf = makeSlug(name)
		}
		target = filepath.Join(base, leaf)
	}
	target, err := s.ValidateUserLocalPath(ctx, target)
	if err != nil {
		return Project{}, err
	}
	if _, statErr := os.Stat(target); statErr == nil {
		return Project{}, fmt.Errorf("target directory already exists: %s", target)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Project{}, statErr
	}
	if s.storageQuotaFn != nil && userID != "" {
		if qErr := s.storageQuotaFn(ctx, userID); qErr != nil {
			return Project{}, qErr
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return Project{}, err
	}
	if err := s.git.CloneWithToken(ctx, remoteURL, target, s.tokenFor(ctx)); err != nil {
		if git.IsLocalPath(remoteURL) {
			err = s.git.CloneWithTokenAllowLocal(ctx, remoteURL, target, s.tokenFor(ctx))
		}
		if err != nil {
			return Project{}, err
		}
	}
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = filepath.Base(target)
	}
	return s.Register(ctx, RegisterInput{
		Name:      displayName,
		RemoteURL: remoteURL,
		LocalPath: target,
	})
}

func runGitInit(ctx context.Context, dir string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "init")
	return cmd.Run()
}
func (s *Service) GetProjectContext(ctx context.Context, projectID string) (*contextbuilder.ProjectContext, error) {
	p, err := s.Get(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return &contextbuilder.ProjectContext{
		ID:            p.ID,
		Name:          p.Name,
		Description:   p.Description,
		LocalPath:     p.LocalPath,
		DefaultBranch: p.DefaultBranch,
		WorkingBranch: p.WorkingBranch,
		LastSyncSHA:   p.LastSyncSHA,
		Rules:         s.EffectiveRules(p),
	}, nil
}

func makeSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	s = slugUnsafeRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "project-" + domain.NewID("")[:6]
	}
	return s
}
