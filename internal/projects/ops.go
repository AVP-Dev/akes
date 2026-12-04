package projects

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrTargetExists     = errors.New("target directory already exists (explicit confirmation required to overwrite)")
	ErrOperationLocked  = errors.New("another repository operation is already running for this project")
	ErrNoLocalClone     = errors.New("project has no local clone")
	ErrNoRemote         = errors.New("project has no remote configured")
	ErrBranchNotFound   = errors.New("branch not found")
	ErrBranchInUse      = errors.New("branch is checked out (switch away before deleting)")
	ErrPushAccessDenied = errors.New("push rejected by remote (insufficient repository access)")
)

// TokenProvider resolves a GitHub token for the current user (empty when unauthenticated).
type TokenProvider func(ctx context.Context) string

// Operations implements clone/copy/fork/sync/branch/worktree management on top of the
// existing Service, git.Client, and GitHub client infrastructure.
type Operations struct {
	svc      *Service
	git      *git.Client
	tokens   TokenProvider
	mu       sync.Mutex
	locks    map[string]*sync.Mutex // per-repo-path operation locks
	progress func(opID, stage string, pct float64)
}

// NewOperations constructs the Operations facade.
func NewOperations(svc *Service, gitClient *git.Client, tokens TokenProvider) *Operations {
	return &Operations{
		svc:    svc,
		git:    gitClient,
		tokens: tokens,
		locks:  make(map[string]*sync.Mutex),
	}
}

// SetProgress installs a progress sink for long operations (clone progress reporting).
func (o *Operations) SetProgress(fn func(opID, stage string, pct float64)) {
	o.progress = fn
}

// SetTokenProvider installs (or replaces) the GitHub token resolver for the current user.
func (o *Operations) SetTokenProvider(fn TokenProvider) {
	o.tokens = fn
}

// lockRepo serializes repository-level operations to prevent conflicting simultaneous
// git commands on the same working directory (worktrees included).
func (o *Operations) lockRepo(path string) (unlock func(), err error) {
	o.mu.Lock()
	m, ok := o.locks[path]
	if !ok {
		m = &sync.Mutex{}
		o.locks[path] = m
	}
	o.mu.Unlock()
	if !m.TryLock() {
		return nil, ErrOperationLocked
	}
	return m.Unlock, nil
}

// TokenFor resolves the current user's GitHub token (never exposed to callers that only clone).
func (o *Operations) TokenFor(ctx context.Context) string {
	if o.tokens == nil {
		return ""
	}
	return o.tokens(ctx)
}

// CloneInput configures a repository clone into a user-selected directory.
type CloneInput struct {
	OwnerRepo string // "owner/name" from the repository browser
	LocalPath string // absolute path or empty for default user repositories dir
	Name      string
}

// Clone registers a GitHub project and clones it into the target directory.
// Never overwrites an existing directory.
func (o *Operations) Clone(ctx context.Context, in CloneInput) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Project{}, errors.New("authenticated user context required")
	}
	ownerRepo := strings.TrimSpace(in.OwnerRepo)
	if _, err := github.ValidateOwnerRepo(ownerRepo); err != nil {
		return Project{}, err
	}
	proj, err := o.svc.RegisterFromGitHub(ctx, ownerRepo)
	if err != nil {
		return Project{}, err
	}
	if proj.LocalPath == "" && in.LocalPath != "" {
		validated, vErr := o.svc.ValidateUserLocalPath(ctx, in.LocalPath)
		if vErr != nil {
			return Project{}, vErr
		}
		proj.LocalPath = validated
	}
	if proj.LocalPath == "" {
		return Project{}, errors.New("no target directory resolved for clone")
	}
	if _, statErr := os.Stat(proj.LocalPath); statErr == nil {
		// Existing registration with a populated directory: keep it, report current state.
		if st, sErr := os.Stat(filepath.Join(proj.LocalPath, ".git")); sErr == nil && st != nil {
			return o.svc.Get(ctx, proj.ID)
		}
		return Project{}, ErrTargetExists
	}
	unlock, lErr := o.lockRepo(filepath.Dir(proj.LocalPath))
	if lErr != nil {
		return Project{}, lErr
	}
	defer unlock()

	if o.progress != nil {
		o.progress(proj.ID, "cloning", 0.05)
	}
	if mkErr := os.MkdirAll(filepath.Dir(proj.LocalPath), 0o750); mkErr != nil {
		return Project{}, mkErr
	}
	token := o.TokenFor(ctx)
	cloneErr := o.git.CloneWithToken(ctx, proj.RemoteURL, proj.LocalPath, token)
	if cloneErr != nil && git.IsLocalPath(proj.RemoteURL) {
		// Server-local mirror source (GHES mirroring setups): allow the file transport
		// only for paths on this host's repositories dir.
		cloneErr = o.git.CloneWithTokenAllowLocal(ctx, proj.RemoteURL, proj.LocalPath, token)
	}
	if cloneErr != nil {
		if o.progress != nil {
			o.progress(proj.ID, "clone_failed", 1.0)
		}
		return Project{}, cloneErr
	}
	if o.progress != nil {
		o.progress(proj.ID, "cloned", 1.0)
	}
	o.svc.store.RecordAudit(ctx, "project", "clone", userID, "project", proj.ID, "ok", map[string]any{
		"github_full_name": proj.GitHubFullName, "local_path": proj.LocalPath,
	})
	return o.svc.Get(ctx, proj.ID)
}

// CopyOptions controls independent local copies.
type CopyOptions struct {
	ProjectID    string
	TargetPath   string
	KeepHistory  bool
	KeepRemote   bool
	AllowReplace bool
}

// Copy creates an independent local copy of a project. Existing targets are never
// overwritten without AllowReplace (explicit user confirmation).
func (o *Operations) Copy(ctx context.Context, opt CopyOptions) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Project{}, errors.New("authenticated user context required")
	}
	src, err := o.svc.Get(ctx, opt.ProjectID)
	if err != nil {
		return Project{}, err
	}
	if src.LocalPath == "" {
		return Project{}, ErrNoLocalClone
	}
	target, err := o.svc.ValidateUserLocalPath(ctx, opt.TargetPath)
	if err != nil {
		return Project{}, err
	}
	if target == src.LocalPath {
		return Project{}, errors.New("copy target equals source directory")
	}
	if _, statErr := os.Lstat(target); statErr == nil {
		if !opt.AllowReplace {
			return Project{}, ErrTargetExists
		}
		if err := os.RemoveAll(target); err != nil {
			return Project{}, fmt.Errorf("remove confirmed target: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return Project{}, err
	}

	unlock, lErr := o.lockRepo(src.LocalPath)
	if lErr != nil {
		return Project{}, lErr
	}
	defer unlock()

	// os.CopyFS semantics: refuse to descend into symlinks, atomic enough via temp dir.
	tmpTarget := target + ".akes-copy-" + domain.NewID("")[:8]
	if err := copyDir(src.LocalPath, tmpTarget); err != nil {
		_ = os.RemoveAll(tmpTarget)
		return Project{}, fmt.Errorf("copy repository: %w", err)
	}
	if !opt.KeepRemote {
		if err := stripRemotes(ctx, o.git, tmpTarget); err != nil {
			_ = os.RemoveAll(tmpTarget)
			return Project{}, err
		}
	}
	if !opt.KeepHistory {
		if err := removeGitMetadata(tmpTarget); err != nil {
			_ = os.RemoveAll(tmpTarget)
			return Project{}, err
		}
	}
	if err := os.Rename(tmpTarget, target); err != nil {
		_ = os.RemoveAll(tmpTarget)
		return Project{}, err
	}
	p, err := o.svc.Register(ctx, RegisterInput{
		Name:           filepath.Base(target),
		Description:    "Copy of " + src.Name,
		GitHubFullName: src.GitHubFullName,
		RemoteURL:      remoteOrNil(opt.KeepRemote, src.RemoteURL),
		LocalPath:      target,
		DefaultBranch:  src.DefaultBranch,
	})
	if err != nil {
		return Project{}, err
	}
	o.svc.store.RecordAudit(ctx, "project", "copy", userID, "project", p.ID, "ok", map[string]any{
		"source": src.ID, "keep_history": opt.KeepHistory, "keep_remote": opt.KeepRemote,
	})
	return p, nil
}

func remoteOrNil(keep bool, remote string) string {
	if keep {
		return remote
	}
	return ""
}

// copyDir recursively copies a directory tree; refuses to follow directory symlinks.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if d.Type()&os.ModeSymlink != 0 {
				return nil // skip symlinked dirs entirely
			}
			return os.MkdirAll(target, 0o750)
		}
		if !d.Type().IsRegular() {
			return nil // skip symlinks, sockets, etc.
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if security.IsSensitivePath(dst) && info.Size() > 4<<20 {
		return fmt.Errorf("%w: %s", security.ErrSensitiveFile, filepath.Base(dst))
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()&0o750|0o400)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// removeGitMetadata deletes .git from a copied tree (history-free copy).
func removeGitMetadata(dir string) error {
	gitDir := filepath.Join(dir, ".git")
	info, err := os.Lstat(gitDir)
	if err != nil {
		return nil // nothing to remove
	}
	if info.IsDir() {
		return os.RemoveAll(gitDir)
	}
	return os.Remove(gitDir)
}

// stripRemotes removes all git remotes from a copied repository.
func stripRemotes(ctx context.Context, g *git.Client, dir string) error {
	out, _, err := g.Raw(ctx, dir, "remote")
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(out) {
		if _, _, err := g.Raw(ctx, dir, "remote", "remove", name); err != nil {
			return err
		}
	}
	return nil
}

// ForkRepo forks a GitHub repository for the current account, registers it, and clones it.
func (o *Operations) ForkRepo(ctx context.Context, projectID string, waitReady bool) (Project, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Project{}, errors.New("authenticated user context required")
	}
	src, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return Project{}, err
	}
	fullName := src.GitHubFullName
	if fullName == "" && src.RemoteURL != "" {
		fullName = repoNameFromURL(src.RemoteURL)
	}
	if fullName == "" {
		return Project{}, errors.New("project is not linked to a GitHub repository")
	}
	forked, err := o.svc.gh.ForkRepo(ctx, fullName)
	if err != nil {
		return Project{}, err
	}
	if waitReady {
		if _, err := o.svc.gh.ForkStatus(ctx, forked.FullName, 5); err != nil {
			return Project{}, err
		}
	}
	p, err := o.svc.Register(ctx, RegisterInput{
		Name:           forked.Name,
		Description:    forked.Description,
		GitHubRepoID:   forked.ID,
		GitHubFullName: forked.FullName,
		RemoteURL:      forked.CloneURL,
		DefaultBranch:  forked.DefaultBranch,
	})
	if err != nil {
		return Project{}, err
	}
	// Configure remotes: origin=fork, upstream=source.
	if src.LocalPath == "" || p.LocalPath == "" {
		return p, nil
	}
	if _, err := os.Stat(p.LocalPath); errors.Is(err, os.ErrNotExist) {
		token := o.TokenFor(ctx)
		if err := o.git.CloneWithToken(ctx, forked.CloneURL, p.LocalPath, token); err != nil {
			return p, err
		}
	}
	if _, _, err := o.git.Raw(ctx, p.LocalPath, "remote", "add", "upstream", src.RemoteURL); err != nil {
		// Upstream may exist already; non-fatal.
		_, _, _ = o.git.Raw(ctx, p.LocalPath, "remote", "set-url", "upstream", src.RemoteURL)
	}
	o.svc.store.RecordAudit(ctx, "project", "fork", userID, "project", p.ID, "ok", map[string]any{
		"source": fullName, "fork": forked.FullName,
	})
	return p, nil
}

// SyncResult reports the outcome of fetch/pull/push.
type SyncResult struct {
	Project Project        `json:"project"`
	Status  git.RepoStatus `json:"status"`
	Pulled  bool           `json:"pulled"`
	Pushed  bool           `json:"pushed"`
	Action  string         `json:"action"`
}

// Sync fetches remote refs and reports working-tree status (no destructive action).
func (o *Operations) Sync(ctx context.Context, projectID string) (SyncResult, error) {
	p, st, err := o.svc.SyncStatus(ctx, projectID)
	if err != nil {
		return SyncResult{}, err
	}
	res := SyncResult{Project: p, Status: st, Action: "fetch"}
	if err == nil {
		res.Status = st
	}
	return res, nil
}

// Pull fast-forwards the current branch to its upstream when the tree is clean.
// Refuses dirty trees and diverged branches (conflict detection surfaces via RepoStatus).
func (o *Operations) Pull(ctx context.Context, projectID string) (SyncResult, error) {
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return SyncResult{}, err
	}
	if p.LocalPath == "" {
		return SyncResult{}, ErrNoLocalClone
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return SyncResult{}, lErr
	}
	defer unlock()

	token := o.TokenFor(ctx)
	if err := o.git.FetchWithToken(ctx, p.LocalPath, token); err != nil {
		return SyncResult{}, err
	}
	st, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return SyncResult{}, err
	}
	if st.Conflicted {
		return SyncResult{}, git.ErrMergeConflict
	}
	if st.Dirty {
		return SyncResult{}, git.ErrDirtyWorkingTree
	}
	if st.Behind == 0 {
		return SyncResult{Project: p, Status: st, Action: "pull"}, nil
	}
	if st.Ahead > 0 {
		return SyncResult{}, git.ErrDivergedBranch
	}
	if err := o.git.PullWithToken(ctx, p.LocalPath, token); err != nil {
		return SyncResult{}, err
	}
	st2, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return SyncResult{}, err
	}
	if p.LastSyncSHA != "" {
		p.LastSyncSHA = st2.HeadSHA
	}
	return SyncResult{Project: p, Status: st2, Pulled: true, Action: "pull"}, nil
}

// Push pushes the current branch to origin (no --force) with token auth when needed.
func (o *Operations) Push(ctx context.Context, projectID string) (SyncResult, error) {
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return SyncResult{}, err
	}
	if p.LocalPath == "" {
		return SyncResult{}, ErrNoLocalClone
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return SyncResult{}, lErr
	}
	defer unlock()

	st, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return SyncResult{}, err
	}
	if st.Dirty {
		return SyncResult{}, git.ErrDirtyWorkingTree
	}
	token := o.TokenFor(ctx)
	if err := o.git.PushWithToken(ctx, p.LocalPath, st.Branch, token); err != nil {
		if strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "permission") {
			return SyncResult{}, ErrPushAccessDenied
		}
		return SyncResult{}, err
	}
	st, err = o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{Project: p, Status: st, Pushed: true, Action: "push"}, nil
}

// BranchInfo describes a local or remote branch.
type BranchInfo struct {
	Name      string `json:"name"`
	Current   bool   `json:"current"`
	Remote    bool   `json:"remote"`
	Protected bool   `json:"protected,omitempty"`
}

// ListBranches returns branches of the local clone with the current marker.
func (o *Operations) ListBranches(ctx context.Context, projectID string) ([]BranchInfo, string, error) {
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return nil, "", err
	}
	if p.LocalPath == "" {
		return nil, "", ErrNoLocalClone
	}
	st, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return nil, "", err
	}
	names, def, err := o.git.Branches(ctx, p.LocalPath)
	if err != nil {
		return nil, "", err
	}
	out := make([]BranchInfo, 0, len(names))
	for _, n := range names {
		b := BranchInfo{Name: n}
		if strings.HasPrefix(n, "remotes/") || (strings.Contains(n, "/") && !strings.HasPrefix(n, "akes/")) {
			b.Remote = true
		}
		b.Name = strings.TrimPrefix(strings.TrimPrefix(n, "remotes/"), "origin/")
		b.Current = b.Name == st.Branch
		if b.Name == p.DefaultBranch {
			b.Protected = true
		}
		out = append(out, b)
	}
	return out, def, nil
}

// CreateBranch creates a new branch from the current HEAD (or base branch) in the local clone.
func (o *Operations) CreateBranch(ctx context.Context, projectID, name string) error {
	if !validBranchName(name) {
		return errors.New("invalid branch name")
	}
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if p.LocalPath == "" {
		return ErrNoLocalClone
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return lErr
	}
	defer unlock()
	if _, _, err := o.git.Raw(ctx, p.LocalPath, "branch", "--", name); err != nil {
		return fmt.Errorf("create branch: %w", err)
	}
	return nil
}

// SwitchBranch checks out an existing branch; refuses dirty working trees to never lose edits.
func (o *Operations) SwitchBranch(ctx context.Context, projectID, name string) error {
	if !validBranchName(name) {
		return errors.New("invalid branch name")
	}
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if p.LocalPath == "" {
		return ErrNoLocalClone
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return lErr
	}
	defer unlock()
	st, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return err
	}
	if st.Dirty {
		return git.ErrDirtyWorkingTree
	}
	if _, _, err := o.git.Raw(ctx, p.LocalPath, "checkout", name); err != nil {
		return fmt.Errorf("switch branch: %w", err)
	}
	return nil
}

// DeleteBranch deletes a local branch safely: never the current branch, never the default
// branch, and only with -d (refuses unmerged work).
func (o *Operations) DeleteBranch(ctx context.Context, projectID, name string) error {
	if !validBranchName(name) {
		return errors.New("invalid branch name")
	}
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if p.LocalPath == "" {
		return ErrNoLocalClone
	}
	if name == p.DefaultBranch {
		return errors.New("refusing to delete the default branch")
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return lErr
	}
	defer unlock()
	st, err := o.git.Status(ctx, p.LocalPath)
	if err != nil {
		return err
	}
	if st.Branch == name {
		return ErrBranchInUse
	}
	if _, _, err := o.git.Raw(ctx, p.LocalPath, "branch", "--delete", "--", name); err != nil {
		return fmt.Errorf("delete branch: %w", err)
	}
	return nil
}

// WorktreeSummary describes one registered worktree of a project.
type WorktreeSummary struct {
	Path       string `json:"path"`
	Branch     string `json:"branch,omitempty"`
	HeadSHA    string `json:"head_sha,omitempty"`
	Bare       bool   `json:"bare"`
	Locked     bool   `json:"locked"`
	AgentInUse bool   `json:"agent_in_use"`
}

// ListWorktrees lists git worktrees registered under the project's main clone.
func (o *Operations) ListWorktrees(ctx context.Context, projectID string) ([]WorktreeSummary, error) {
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if p.LocalPath == "" {
		return nil, ErrNoLocalClone
	}
	out, stderr, err := o.git.Raw(ctx, p.LocalPath, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("worktree list: %w (%s)", err, strings.TrimSpace(stderr))
	}
	var res []WorktreeSummary
	var cur *WorktreeSummary
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "worktree "):
			if cur != nil {
				res = append(res, *cur)
			}
			cur = &WorktreeSummary{Path: strings.TrimPrefix(line, "worktree ")}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.HeadSHA = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimPrefix(line, "branch ")
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case strings.HasPrefix(line, "locked"):
			cur.Locked = true
		}
	}
	if cur != nil {
		res = append(res, *cur)
	}
	return res, nil
}

// AddWorktree creates an isolated working copy on a new branch for parallel agent work.
// Returns the worktree path.
func (o *Operations) AddWorktree(ctx context.Context, projectID, branch, basePath string) (WorktreeSummary, error) {
	if !validBranchName(branch) {
		return WorktreeSummary{}, errors.New("invalid branch name")
	}
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return WorktreeSummary{}, err
	}
	if p.LocalPath == "" {
		return WorktreeSummary{}, ErrNoLocalClone
	}
	wtPath := basePath
	if wtPath == "" {
		wtPath = filepath.Join(filepath.Dir(p.LocalPath), p.Slug+"-wt-"+makeSlug(branch))
	}
	wtPath, err = o.svc.ValidateUserLocalPath(ctx, wtPath)
	if err != nil {
		return WorktreeSummary{}, err
	}
	if _, statErr := os.Lstat(wtPath); statErr == nil {
		return WorktreeSummary{}, ErrTargetExists
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return WorktreeSummary{}, lErr
	}
	defer unlock()
	if err := o.git.WorktreeAdd(ctx, p.LocalPath, wtPath, branch, ""); err != nil {
		return WorktreeSummary{}, err
	}
	o.svc.store.RecordAudit(ctx, "project", "worktree_add", domain.UserIDFromContext(ctx), "project", p.ID, "ok", map[string]any{
		"path": wtPath, "branch": branch,
	})
	return WorktreeSummary{Path: wtPath, Branch: branch}, nil
}

// RemoveWorktree removes a worktree; refuses when the working copy is dirty without force.
func (o *Operations) RemoveWorktree(ctx context.Context, projectID, wtPath string, force bool) error {
	p, err := o.svc.Get(ctx, projectID)
	if err != nil {
		return err
	}
	if p.LocalPath == "" {
		return ErrNoLocalClone
	}
	wtPath, err = o.svc.ValidateUserLocalPath(ctx, wtPath)
	if err != nil {
		return err
	}
	unlock, lErr := o.lockRepo(p.LocalPath)
	if lErr != nil {
		return lErr
	}
	defer unlock()
	if !force {
		if st, sErr := o.git.Status(ctx, wtPath); sErr == nil && st.Dirty {
			return git.ErrDirtyWorkingTree
		}
	}
	if err := o.git.WorktreeRemove(ctx, p.LocalPath, wtPath, force); err != nil {
		return err
	}
	o.svc.store.RecordAudit(ctx, "project", "worktree_remove", domain.UserIDFromContext(ctx), "project", p.ID, "ok", map[string]any{"path": wtPath})
	return nil
}

func validBranchName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return false
	}
	if strings.HasPrefix(name, "-") || strings.Contains(name, "..") || strings.Contains(name, " ") {
		return false
	}
	if strings.HasPrefix(name, "refs/") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "//") {
		return false
	}
	cmd := exec.Command("git", "check-ref-format", "--branch", name)
	if err := cmd.Run(); err != nil {
		return false
	}
	return true
}

// repoNameFromURL extracts owner/name from an https GitHub remote URL (never with credentials).
func repoNameFromURL(remote string) string {
	s := strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	s = strings.TrimPrefix(s, "https://github.com/")
	s = strings.TrimPrefix(s, "git@github.com:")
	s = strings.Replace(s, ":", "/", 1)
	if strings.Count(s, "/") != 1 {
		return ""
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || strings.ContainsAny(part, "@ \t") {
			return ""
		}
	}
	return s
}

// Timeout caps long git network operations invoked from request handlers.
const gitNetworkTimeout = 10 * time.Minute

// WithTimeout wraps ctx for clone/fork/pull/push handlers.
func WithTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, gitNetworkTimeout)
}
