package git

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
type Client struct {
	// trustedTokenHosts is an immutable snapshot of the only hosts that may receive a
	// GitHub token in an Authorization header. Always includes github.com; GHES adds its
	// configured host. nil means default: github.com only. Replaced atomically (single
	// pointer store) on configuration changes; readers never observe a partially
	// built map, so no locking is required on the read path.
	trustedTokenHosts atomic.Pointer[map[string]struct{}]
}

func NewClient() *Client { return &Client{} }

// SetTrustedTokenHosts configures the hosts eligible for GitHub token authentication
// (github.com is always implied; callers add the configured GHES API/OAuth host).
// Builds a fresh immutable map and swaps it atomically; concurrent readers keep using
// the previous snapshot until the swap. Pass nil to reset to the default.
func (c *Client) SetTrustedTokenHosts(hosts []string) {
	snapshot := make(map[string]struct{}, len(hosts)+1)
	snapshot["github.com"] = struct{}{}
	for _, h := range hosts {
		h = normalizeHost(h)
		if h != "" {
			snapshot[h] = struct{}{}
		}
	}
	c.trustedTokenHosts.Store(&snapshot)
}

// isTrustedTokenHost reports whether host may receive the user's GitHub token.
func (c *Client) isTrustedTokenHost(host string) bool {
	if host == "" {
		return false
	}
	snapshot := c.trustedTokenHosts.Load()
	if snapshot == nil {
		return host == "github.com"
	}
	_, ok := (*snapshot)[host]
	return ok
}

// normalizeHost lowercases and strips scheme, port, userinfo, and trailing slashes.
func normalizeHost(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u), "https://"), "http://")
	if i := strings.IndexAny(u, "/"); i >= 0 {
		u = u[:i]
	}
	if strings.Contains(u, "@") {
		return "" // userinfo in host configuration is never accepted
	}
	if i := strings.LastIndex(u, ":"); i >= 0 {
		u = u[:i]
	}
	return strings.TrimSpace(u)
}

// authToken describes per-operation HTTPS credentials. The token is passed to git exclusively
// via process environment (http.extraHeader config scoped to this invocation) and is never
// written to .git/config, remote URLs, argv, or logs. host scopes the extraheader to the
// remote host (github.com or a GitHub Enterprise Server host).
type authToken struct {
	user  string
	token string
	host  string
}

// newAuthToken derives the credential for remoteURL: token auth applies ONLY to HTTPS
// remotes on trusted hosts (github.com, www.github.com, or the explicitly configured GHES
// host). A token is never sent to an arbitrary origin host.
func (c *Client) newAuthToken(remoteURL, token string) *authToken {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	host := httpHostFromRemote(remoteURL)
	if !c.isTrustedTokenHost(host) {
		return nil
	}
	return &authToken{user: "x-access-token", token: token, host: host}
}

// httpHostFromRemote extracts the HTTPS host from a remote URL. Returns "" for non-HTTPS
// remotes (SSH, file, local paths) and for URLs embedding userinfo credentials.
func httpHostFromRemote(remoteURL string) string {
	u := strings.TrimSpace(remoteURL)
	if !strings.HasPrefix(strings.ToLower(u), "https://") {
		return ""
	}
	rest := u[len("https://"):]
	if i := strings.IndexAny(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	// Never authenticate remotes that embed userinfo credentials in the URL.
	if strings.Contains(rest, "@") {
		return ""
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		rest = rest[:i] // strip port
	}
	rest = strings.ToLower(strings.TrimSpace(rest))
	if rest == "" || strings.ContainsAny(rest, " \t\\") {
		return ""
	}
	if rest == "www.github.com" {
		return "github.com"
	}
	return rest
}

func (c *Client) runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	return c.runGitToken(ctx, nil, dir, args...)
}

func (c *Client) runGitToken(ctx context.Context, auth *authToken, dir string, args ...string) (string, string, error) {
	// Disable repo-local hooks and fsmonitor so untrusted repositories or tampered worktree
	// metadata can never execute arbitrary commands on the AKES host.
	safeArgs := make([]string, 0, 8+len(args))
	safeArgs = append(safeArgs,
		"-c", "core.hooksPath="+os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "advice.detachedHead=false",
		"-c", "submodule.recurse=false",
	)
	safeArgs = append(safeArgs, args...)
	cmd := exec.CommandContext(ctx, "git", safeArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if auth != nil && auth.token != "" {
		// GIT_CONFIG_COUNT/KEY/VALUE injects http.extraheader only for this process.
		// The header is scoped to the remote host (github.com or a GHES host) so the
		// credential is sent only to the origin being authenticated.
		// The credential never reaches disk or the repository configuration.
		cmd.Env = append(cmd.Env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.https://"+auth.host+"/.extraheader",
			"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+basicAuth(auth.user, auth.token),
		)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// Status inspects branch, HEAD SHA, ahead/behind counts, dirty files, and conflicts.
func (c *Client) Status(ctx context.Context, repoDir string) (RepoStatus, error) {
	out, stderr, err := c.runGit(ctx, repoDir, "status", "--porcelain=v2", "--branch", "-z")
	if err != nil {
		return RepoStatus{}, fmt.Errorf("git status: %w (%s)", err, strings.TrimSpace(stderr))
	}
	st := RepoStatus{}
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		line := entries[i]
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
			if parts := strings.SplitN(line, " ", 11); len(parts) == 11 {
				st.ChangedList = append(st.ChangedList, parts[10])
			}
		case strings.HasPrefix(line, "2 "):
			st.Dirty = true
			if parts := strings.SplitN(line, " ", 10); len(parts) == 10 {
				st.ChangedList = append(st.ChangedList, parts[9])
			}
			// -z emits the original path as the next NUL-separated record for renames/copies.
			i++
		case strings.HasPrefix(line, "1 "):
			st.Dirty = true
			if parts := strings.SplitN(line, " ", 9); len(parts) == 9 {
				st.ChangedList = append(st.ChangedList, parts[8])
			}
		case strings.HasPrefix(line, "? "):
			st.Dirty = true
			st.ChangedList = append(st.ChangedList, strings.TrimPrefix(line, "? "))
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
	_, stderr, err := c.runGit(ctx, "", "-c", "protocol.file.allow=never", "clone", "--", remoteURL, destDir)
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

// WorktreeDiff returns tracked diff (staged/unstaged/deleted against baseSHA or HEAD) plus untracked new files.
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
	var sb strings.Builder
	sb.WriteString(out)

	untrackedRaw, _, uErr := c.runGit(ctx, worktreePath, "ls-files", "--others", "--exclude-standard", "-z")
	if uErr == nil && untrackedRaw != "" {
		files := strings.Split(untrackedRaw, "\x00")
		count := 0
		for _, f := range files {
			if f == "" || strings.HasPrefix(f, "-") {
				continue
			}
			count++
			if count > 100 {
				sb.WriteString("\n# [additional untracked files omitted from diff]\n")
				break
			}
			// `git diff --no-index` exits with code 1 when differences exist.
			uDiff, _, _ := c.runGit(ctx, worktreePath, "diff", "--no-index", "--", os.DevNull, f)
			if uDiff != "" {
				if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
					sb.WriteByte('\n')
				}
				sb.WriteString(uDiff)
			}
		}
	}
	return sb.String(), nil
}

// CommitAll stages changes inside worktreePath and creates a commit if anything changed (requires PUBLISH approval).
// If working tree is already clean and HEAD differs from baseSHA, it returns the current HEAD SHA.
func (c *Client) CommitAll(ctx context.Context, worktreePath, message string) (string, error) {
	if strings.TrimSpace(message) == "" {
		return "", errors.New("commit message is required")
	}
	st, err := c.Status(ctx, worktreePath)
	if err != nil {
		return "", err
	}
	if st.Dirty {
		if _, stderr, err := c.runGit(ctx, worktreePath, "add", "-A"); err != nil {
			return "", fmt.Errorf("git add: %w (%s)", err, strings.TrimSpace(stderr))
		}
		commitArgs := make([]string, 0, 7)
		if nameOut, _, err := c.runGit(ctx, worktreePath, "config", "--get", "user.name"); err != nil || strings.TrimSpace(nameOut) == "" {
			commitArgs = append(commitArgs, "-c", "user.name=AKES")
		}
		if emailOut, _, err := c.runGit(ctx, worktreePath, "config", "--get", "user.email"); err != nil || strings.TrimSpace(emailOut) == "" {
			commitArgs = append(commitArgs, "-c", "user.email=akes@local")
		}
		commitArgs = append(commitArgs, "commit", "-m", message)
		if _, stderr, err := c.runGit(ctx, worktreePath, commitArgs...); err != nil {
			return "", fmt.Errorf("git commit: %w (%s)", err, strings.TrimSpace(stderr))
		}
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

// FetchWithToken updates remote refs safely without touching the working tree,
// authenticating GitHub HTTPS remotes with the token (required for private repositories).
func (c *Client) FetchWithToken(ctx context.Context, repoDir, token string) error {
	// Skip if no remote configured (local-only project)
	remOut, _, err := c.runGit(ctx, repoDir, "remote")
	if err != nil {
		return err
	}
	if strings.TrimSpace(remOut) == "" {
		return nil
	}
	auth := c.newAuthTokenFromRepo(ctx, repoDir, token)
	_, stderr, err := c.runGitToken(ctx, auth, repoDir, "fetch", "--prune")
	if err != nil {
		return fmt.Errorf("git fetch: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// PullWithToken fast-forwards the current branch (git pull --ff-only) authenticating
// GitHub HTTPS remotes with the token. Never merges or rebases, never force-updates.
func (c *Client) PullWithToken(ctx context.Context, repoDir, token string) error {
	auth := c.newAuthTokenFromRepo(ctx, repoDir, token)
	_, stderr, err := c.runGitToken(ctx, auth, repoDir, "pull", "--ff-only")
	if err != nil {
		return fmt.Errorf("git pull: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// Raw runs a git command in dir and returns stdout, stderr, and error, applying the same
// hook/fsmonitor safety hardening as all other operations.
func (c *Client) Raw(ctx context.Context, dir string, args ...string) (string, string, error) {
	return c.runGit(ctx, dir, args...)
}

// basicAuth encodes user/token for HTTP basic authentication (RFC 7617), in memory only.
func basicAuth(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
}

// CloneWithToken clones remoteURL into destDir authenticating GitHub HTTPS remotes with the
// given token. The token is injected per-process and never persisted.
func (c *Client) CloneWithToken(ctx context.Context, remoteURL, destDir, token string) error {
	return c.clone(ctx, remoteURL, destDir, token, false)
}

// CloneWithTokenAllowLocal clones from a local filesystem path (server-side mirrors and tests).
// The file transport remains forbidden for regular clones so untrusted repositories can never
// reference local paths.
func (c *Client) CloneWithTokenAllowLocal(ctx context.Context, remoteURL, destDir, token string) error {
	return c.clone(ctx, remoteURL, destDir, token, true)
}

func (c *Client) clone(ctx context.Context, remoteURL, destDir, token string, allowLocal bool) error {
	if strings.TrimSpace(remoteURL) == "" || strings.TrimSpace(destDir) == "" {
		return errors.New("remoteURL and destDir are required")
	}
	if strings.HasPrefix(remoteURL, "-") || strings.HasPrefix(destDir, "-") {
		return errors.New("invalid git clone argument")
	}
	transportArgs := []string{"-c", "protocol.file.allow=never"}
	if allowLocal && IsLocalPath(remoteURL) {
		transportArgs = []string{"-c", "protocol.file.allow=always"}
	}
	auth := c.newAuthToken(remoteURL, token)
	args := append([]string{}, transportArgs...)
	args = append(args, "clone", "--", remoteURL, destDir)
	_, stderr, err := c.runGitToken(ctx, auth, "", args...)
	if err != nil {
		return fmt.Errorf("git clone: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// IsLocalPath reports whether remoteURL refers to a filesystem path rather than a network URL.
func IsLocalPath(remoteURL string) bool {
	return strings.HasPrefix(remoteURL, "/") || strings.HasPrefix(remoteURL, "./") || !strings.Contains(remoteURL, "://")
}

// PushWithToken pushes branch to origin authenticating GitHub HTTPS remotes with the token.
// Never uses --force.
func (c *Client) PushWithToken(ctx context.Context, worktreePath, branch, token string) error {
	if strings.TrimSpace(branch) == "" || strings.HasPrefix(branch, "-") {
		return errors.New("valid branch name is required")
	}
	auth := c.newAuthTokenFromRepo(ctx, worktreePath, token)
	_, stderr, err := c.runGitToken(ctx, auth, worktreePath, "push", "-u", "origin", branch)
	if err != nil {
		return fmt.Errorf("git push: %w (%s)", err, strings.TrimSpace(stderr))
	}
	return nil
}

// newAuthTokenFromRepo derives credentials from the repository's origin remote URL, so
// fetch/pull/push authenticate against whatever host origin points at (github.com or GHES).
// Returns nil when no token is configured or origin is not an HTTPS remote.
func (c *Client) newAuthTokenFromRepo(ctx context.Context, repoDir, token string) *authToken {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	out, _, err := c.runGit(ctx, repoDir, "remote", "get-url", "origin")
	if err != nil {
		return nil
	}
	return c.newAuthToken(out, token)
}
