package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	ErrDirtyWorkingTree = errors.New("repository has uncommitted changes")
	ErrDivergedBranch   = errors.New("local branch has diverged from remote")
	ErrMergeConflict    = errors.New("repository has unresolved merge conflicts")
)

// RepoStatus summarizes the checked-out Git repository state.
type RepoStatus struct {
	Branch      string   `json:"branch"`
	HeadSHA     string   `json:"head_sha"`
	Upstream    string   `json:"upstream,omitempty"`
	Ahead       int      `json:"ahead"`
	Behind      int      `json:"behind"`
	Dirty       bool     `json:"dirty"`
	Conflicted  bool     `json:"conflicted"`
	ChangedList []string `json:"changed_files,omitempty"`
}

// CommitEntry represents a single commit in git log.
type CommitEntry struct {
	SHA     string `json:"sha"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

// Client executes Git CLI operations safely without shell interpolation.
type Client struct{}

func NewClient() *Client { return &Client{} }

func (c *Client) runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// Status inspects branch, HEAD SHA, ahead/behind counts, dirty files, and conflicts.
func (c *Client) Status(ctx context.Context, repoDir string) (RepoStatus, error) {
	out, stderr, err := c.runGit(ctx, repoDir, "status", "--porcelain=v2", "--branch")
	if err != nil {
		return RepoStatus{}, fmt.Errorf("git status: %w (%s)", err, strings.TrimSpace(stderr))
	}
	st := RepoStatus{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			sha := strings.TrimPrefix(line, "# branch.oid ")
			if sha != "(initial)" {
				st.HeadSHA = sha
			}
		case strings.HasPrefix(line, "# branch.head "):
			st.Branch = strings.TrimPrefix(line, "# branch.head ")
		case strings.HasPrefix(line, "# branch.upstream "):
			st.Upstream = strings.TrimPrefix(line, "# branch.upstream ")
		case strings.HasPrefix(line, "# branch.ab "):
			ab := strings.Fields(strings.TrimPrefix(line, "# branch.ab "))
			for _, tok := range ab {
				if strings.HasPrefix(tok, "+") {
					st.Ahead, _ = strconv.Atoi(strings.TrimPrefix(tok, "+"))
				} else if strings.HasPrefix(tok, "-") {
					st.Behind, _ = strconv.Atoi(strings.TrimPrefix(tok, "-"))
				}
			}
		case strings.HasPrefix(line, "u "):
			st.Conflicted = true
			st.Dirty = true
			parts := strings.Fields(line)
			st.ChangedList = append(st.ChangedList, parts[len(parts)-1])
		case strings.HasPrefix(line, "1 ") || strings.HasPrefix(line, "2 ") || strings.HasPrefix(line, "? "):
			st.Dirty = true
			parts := strings.Fields(line)
			st.ChangedList = append(st.ChangedList, parts[len(parts)-1])
		}
	}
	return st, nil
}

// Fetch updates remote refs safely without touching the working tree.
func (c *Client) Fetch(ctx context.Context, repoDir string) error {
	// Skip if no remote configured (local-only project)
	remOut, _, err := c.runGit(ctx, repoDir, "remote")
	if err != nil {
		return err
	}
	if strings.TrimSpace(remOut) == "" {
		return nil
	}
	_, stderr, err := c.runGit(ctx, repoDir, "fetch", "--prune")
	if err != nil {
		return fmt.Errorf("git fetch: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// SyncSafe fetches remote refs, checks dirty/diverged/conflict state, and returns pinned HEAD SHA.
// It NEVER runs reset --hard, discards local edits, or force-switches branches.
func (c *Client) SyncSafe(ctx context.Context, repoDir string) (RepoStatus, error) {
	if err := c.Fetch(ctx, repoDir); err != nil {
		return RepoStatus{}, err
	}
	st, err := c.Status(ctx, repoDir)
	if err != nil {
		return st, err
	}
	if st.Conflicted {
		return st, ErrMergeConflict
	}
	if st.Dirty {
		return st, ErrDirtyWorkingTree
	}
	if st.Ahead > 0 && st.Behind > 0 {
		return st, ErrDivergedBranch
	}
	return st, nil
}

// Clone clones remoteURL into destDir.
func (c *Client) Clone(ctx context.Context, remoteURL, destDir string) error {
	if strings.TrimSpace(remoteURL) == "" || strings.TrimSpace(destDir) == "" {
		return errors.New("remoteURL and destDir are required")
	}
	// Reject suspicious option injection via leading dashes.
	if strings.HasPrefix(remoteURL, "-") || strings.HasPrefix(destDir, "-") {
		return errors.New("invalid git clone argument")
	}
	_, stderr, err := c.runGit(ctx, "", "clone", "--", remoteURL, destDir)
	if err != nil {
		return fmt.Errorf("git clone: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// Branches returns local and remote branches plus the detected default branch.
func (c *Client) Branches(ctx context.Context, repoDir string) (branches []string, defaultBranch string, err error) {
	out, stderr, err := c.runGit(ctx, repoDir, "branch", "-a", "--format=%(refname:short)")
	if err != nil {
		return nil, "", fmt.Errorf("git branch: %w (%s)", err, strings.TrimSpace(stderr))
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasSuffix(line, "/HEAD") {
			branches = append(branches, line)
		}
	}
	if sym, _, symErr := c.runGit(ctx, repoDir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); symErr == nil {
		defaultBranch = strings.TrimPrefix(strings.TrimSpace(sym), "origin/")
	}
	if defaultBranch == "" {
		if cur, _, curErr := c.runGit(ctx, repoDir, "rev-parse", "--abbrev-ref", "HEAD"); curErr == nil {
			defaultBranch = strings.TrimSpace(cur)
		}
	}
	return branches, defaultBranch, nil
}

// Log returns recent commits.
func (c *Client) Log(ctx context.Context, repoDir, ref string, limit int) ([]CommitEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []string{"log", fmt.Sprintf("-n%d", limit), "--format=%H%x1f%an%x1f%aI%x1f%s"}
	if ref != "" && !strings.HasPrefix(ref, "-") {
		args = append(args, ref)
	}
	out, stderr, err := c.runGit(ctx, repoDir, args...)
	if err != nil {
		return nil, fmt.Errorf("git log: %w (%s)", err, strings.TrimSpace(stderr))
	}
	var res []CommitEntry
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\x1f", 4)
		if len(parts) == 4 {
			res = append(res, CommitEntry{SHA: parts[0], Author: parts[1], Date: parts[2], Subject: parts[3]})
		}
	}
	return res, nil
}

// Diff returns git diff between refs or in working tree.
func (c *Client) Diff(ctx context.Context, repoDir, baseRef, targetRef string) (string, error) {
	args := []string{"diff"}
	if baseRef != "" && !strings.HasPrefix(baseRef, "-") {
		if targetRef != "" && !strings.HasPrefix(targetRef, "-") {
			args = append(args, baseRef+".."+targetRef)
		} else {
			args = append(args, baseRef)
		}
	}
	out, stderr, err := c.runGit(ctx, repoDir, args...)
	if err != nil {
		return "", fmt.Errorf("git diff: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return out, nil
}

// Show displays commit or file content at revision.
func (c *Client) Show(ctx context.Context, repoDir, rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", errors.New("valid revision is required")
	}
	out, stderr, err := c.runGit(ctx, repoDir, "show", rev)
	if err != nil {
		return "", fmt.Errorf("git show: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return out, nil
}

// WorktreeAdd creates a new Git worktree at worktreePath checked out to a new branch from baseSHA.
func (c *Client) WorktreeAdd(ctx context.Context, repoDir, worktreePath, branchName, baseSHA string) error {
	if strings.HasPrefix(worktreePath, "-") || strings.HasPrefix(branchName, "-") || strings.HasPrefix(baseSHA, "-") {
		return errors.New("invalid worktree parameter")
	}
	absWT, err := filepath.Abs(worktreePath)
	if err != nil {
		return err
	}
	args := []string{"worktree", "add", "-b", branchName, absWT}
	if baseSHA != "" {
		args = append(args, baseSHA)
	}
	_, stderr, err := c.runGit(ctx, repoDir, args...)
	if err != nil {
		return fmt.Errorf("git worktree add: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// WorktreeRemove removes a worktree cleanly.
func (c *Client) WorktreeRemove(ctx context.Context, repoDir, worktreePath string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, worktreePath)
	_, stderr, err := c.runGit(ctx, repoDir, args...)
	if err != nil {
		return fmt.Errorf("git worktree remove: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// ChangedFiles returns modified and untracked file paths inside worktreePath.
func (c *Client) ChangedFiles(ctx context.Context, worktreePath string) ([]string, error) {
	st, err := c.Status(ctx, worktreePath)
	if err != nil {
		return nil, err
	}
	return st.ChangedList, nil
}

// WorktreeDiff returns both tracked diff (against baseSHA or HEAD) and status summary for a worktree.
func (c *Client) WorktreeDiff(ctx context.Context, worktreePath, baseSHA string) (string, error) {
	args := []string{"diff"}
	if baseSHA != "" && !strings.HasPrefix(baseSHA, "-") {
		args = append(args, baseSHA)
	} else {
		args = append(args, "HEAD")
	}
	out, stderr, err := c.runGit(ctx, worktreePath, args...)
	if err != nil {
		return "", fmt.Errorf("worktree diff: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return out, nil
}

// CommitAll stages changes inside worktreePath and creates a commit (requires PUBLISH approval).
func (c *Client) CommitAll(ctx context.Context, worktreePath, message string) (string, error) {
	if strings.TrimSpace(message) == "" {
		return "", errors.New("commit message is required")
	}
	if _, stderr, err := c.runGit(ctx, worktreePath, "add", "-A"); err != nil {
		return "", fmt.Errorf("git add: %w (%s)", err, strings.TrimSpace(stderr))
	}
	if _, stderr, err := c.runGit(ctx, worktreePath, "commit", "-m", message); err != nil {
		return "", fmt.Errorf("git commit: %w (%s)", err, strings.TrimSpace(stderr))
	}
	sha, stderr, err := c.runGit(ctx, worktreePath, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(sha), nil
}

// PushBranch pushes branch to origin without --force (requires PUBLISH approval).
func (c *Client) PushBranch(ctx context.Context, worktreePath, branch string) error {
	if strings.TrimSpace(branch) == "" || strings.HasPrefix(branch, "-") {
		return errors.New("valid branch name is required")
	}
	_, stderr, err := c.runGit(ctx, worktreePath, "push", "-u", "origin", branch)
	if err != nil {
		return fmt.Errorf("git push: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}
