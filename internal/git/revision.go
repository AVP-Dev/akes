package git

// Revision snapshot & deterministic canonical revision identity.
// Adapted from AVP-Dev/talos (commit e08b8192ce094a39531daa2447014c2609af459d, src/revision.rs):
// - Bounded patch capture (--binary --no-ext-diff --no-renames + sorted untracked --no-index diffs)
// - Fail closed when patch exceeds cap (never emit a truncated patch hash as full revision identity)
// - Canonical SHA-256 RevisionID binding base commit, HEAD, changed paths, and full patch hash.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DefaultMaxPatchBytes limits full deterministic patch capture to 2 MiB so huge binary/generated
	// trees fail closed rather than silently hashing a truncated patch as a complete revision.
	DefaultMaxPatchBytes = 2 * 1024 * 1024

	// DefaultMaxUntrackedFiles limits individual git diff --no-index invocations per snapshot.
	DefaultMaxUntrackedFiles = 200
)

var (
	// ErrPatchTooLarge indicates full patch capture exceeded the configured byte or file ceiling.
	ErrPatchTooLarge = errors.New("revision patch exceeds maximum deterministic capture limit")

	// ErrRevisionMismatch indicates the workspace state changed after a revision was verified/reviewed.
	ErrRevisionMismatch = errors.New("workspace revision does not match verified revision")
)

// RevisionSnapshot records a canonical, tamper-evident workspace change snapshot.
type RevisionSnapshot struct {
	RevisionID      string   `json:"revision_id"`
	BaseCommitSHA   string   `json:"base_commit_sha,omitempty"`
	HeadSHA         string   `json:"head_sha,omitempty"`
	ChangedPaths    []string `json:"changed_paths,omitempty"`
	UntrackedPaths  []string `json:"untracked_paths,omitempty"`
	Patch           string   `json:"-"`
	PatchSHA256     string   `json:"patch_sha256"`
	PatchBytes      int      `json:"patch_bytes"`
	HasBinaryChange bool     `json:"has_binary_change"`
}

func (c *Client) runGitBounded(ctx context.Context, dir string, maxBytes int, allowExit1 bool, args ...string) ([]byte, string, int, error) {
	safeArgs := make([]string, 0, 6+len(args))
	safeArgs = append(safeArgs, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false", "-c", "advice.detachedHead=false")
	safeArgs = append(safeArgs, args...)
	cmd := exec.CommandContext(ctx, "git", safeArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", -1, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, "", -1, err
	}

	limit := int64(maxBytes) + 1
	limited := io.LimitReader(stdoutPipe, limit)
	out, readErr := io.ReadAll(limited)
	waitErr := cmd.Wait()
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if len(out) > maxBytes {
		return nil, stderr.String(), exitCode, ErrPatchTooLarge
	}
	if readErr != nil {
		return nil, stderr.String(), exitCode, readErr
	}
	if waitErr != nil && !(allowExit1 && exitCode == 1) {
		return nil, stderr.String(), exitCode, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), waitErr, strings.TrimSpace(stderr.String()))
	}
	return out, stderr.String(), exitCode, nil
}

// CaptureRevisionSnapshot computes a deterministic canonical RevisionSnapshot of worktreePath
// relative to baseCommitSHA (or HEAD if baseCommitSHA is empty), failing closed if patch capture
// would require truncation.
func (c *Client) CaptureRevisionSnapshot(ctx context.Context, worktreePath, baseCommitSHA string, maxPatchBytes int) (RevisionSnapshot, error) {
	if maxPatchBytes <= 0 {
		maxPatchBytes = DefaultMaxPatchBytes
	}
	if strings.HasPrefix(baseCommitSHA, "-") {
		return RevisionSnapshot{}, errors.New("invalid base_commit_sha")
	}

	headOut, _, err := c.runGit(ctx, worktreePath, "rev-parse", "--verify", "HEAD")
	headSHA := ""
	if err == nil {
		headSHA = strings.TrimSpace(headOut)
	}
	diffTarget := strings.TrimSpace(baseCommitSHA)
	if diffTarget == "" {
		diffTarget = "HEAD"
	}

	st, err := c.Status(ctx, worktreePath)
	if err != nil {
		return RevisionSnapshot{}, err
	}

	pathSet := make(map[string]struct{}, len(st.ChangedList))
	addPath := func(p string) {
		p = filepath.ToSlash(strings.TrimSpace(p))
		if p != "" {
			pathSet[p] = struct{}{}
		}
	}
	for _, p := range st.ChangedList {
		addPath(p)
	}

	// Include paths committed on the worktree branch since diffTarget.
	if headSHA != "" {
		diffNamesOut, stderr, diffNamesErr := c.runGit(ctx, worktreePath, "diff", "--name-only", "-z", diffTarget)
		if diffNamesErr != nil {
			return RevisionSnapshot{}, fmt.Errorf("git diff --name-only: %w (%s)", diffNamesErr, strings.TrimSpace(stderr))
		}
		for _, p := range strings.Split(diffNamesOut, "\x00") {
			addPath(p)
		}
	}

	// Collect untracked non-ignored files sorted deterministically.
	untrackedRaw, stderr, uErr := c.runGit(ctx, worktreePath, "ls-files", "--others", "--exclude-standard", "-z")
	if uErr != nil {
		return RevisionSnapshot{}, fmt.Errorf("git ls-files untracked: %w (%s)", uErr, strings.TrimSpace(stderr))
	}
	var untrackedPaths []string
	for _, p := range strings.Split(untrackedRaw, "\x00") {
		p = filepath.ToSlash(strings.TrimSpace(p))
		if p == "" || strings.HasPrefix(p, "-") {
			continue
		}
		untrackedPaths = append(untrackedPaths, p)
		addPath(p)
	}
	sort.Strings(untrackedPaths)

	if len(untrackedPaths) > DefaultMaxUntrackedFiles {
		return RevisionSnapshot{}, fmt.Errorf("%w: %d untracked files exceed cap %d", ErrPatchTooLarge, len(untrackedPaths), DefaultMaxUntrackedFiles)
	}

	changedPaths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		changedPaths = append(changedPaths, p)
	}
	sort.Strings(changedPaths)

	// Capture tracked + committed-on-branch deterministic diff against diffTarget.
	var patchBuf bytes.Buffer
	if headSHA != "" {
		trackedPatch, _, _, pErr := c.runGitBounded(ctx, worktreePath, maxPatchBytes, false,
			"diff", "--binary", "--no-ext-diff", "--no-renames", diffTarget)
		if pErr != nil {
			return RevisionSnapshot{}, pErr
		}
		patchBuf.Write(trackedPatch)
	}

	// Append sorted untracked file diffs deterministically.
	for _, p := range untrackedPaths {
		rem := maxPatchBytes - patchBuf.Len()
		if rem <= 0 {
			return RevisionSnapshot{}, ErrPatchTooLarge
		}
		uPatch, _, _, uDiffErr := c.runGitBounded(ctx, worktreePath, rem, true,
			"diff", "--binary", "--no-ext-diff", "--no-index", "--", os.DevNull, p)
		if uDiffErr != nil {
			return RevisionSnapshot{}, uDiffErr
		}
		if len(uPatch) > 0 {
			if patchBuf.Len() > 0 && patchBuf.Bytes()[patchBuf.Len()-1] != '\n' {
				patchBuf.WriteByte('\n')
			}
			if patchBuf.Len()+len(uPatch) > maxPatchBytes {
				return RevisionSnapshot{}, ErrPatchTooLarge
			}
			patchBuf.Write(uPatch)
		}
	}

	patchStr := patchBuf.String()
	hasBinary := strings.Contains(patchStr, "GIT binary patch\n") || strings.Contains(patchStr, "Binary files ")
	return buildRevisionSnapshot(baseCommitSHA, headSHA, changedPaths, untrackedPaths, patchStr, hasBinary), nil
}

// CaptureDirectorySnapshot computes a deterministic RevisionSnapshot for a non-Git workspace directory.
func CaptureDirectorySnapshot(wsDir string, maxPatchBytes int) (RevisionSnapshot, error) {
	if maxPatchBytes <= 0 {
		maxPatchBytes = DefaultMaxPatchBytes
	}
	var relPaths []string
	err := filepath.WalkDir(wsDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(wsDir, p)
		if rErr != nil {
			return rErr
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return RevisionSnapshot{}, err
	}
	sort.Strings(relPaths)

	var buf bytes.Buffer
	hasBinary := false
	for _, rel := range relPaths {
		data, rErr := os.ReadFile(filepath.Join(wsDir, filepath.FromSlash(rel)))
		if rErr != nil {
			return RevisionSnapshot{}, rErr
		}
		if bytes.IndexByte(data, 0) >= 0 {
			hasBinary = true
		}
		header := fmt.Sprintf("+++ %s (%d bytes)\n", rel, len(data))
		if buf.Len()+len(header)+len(data)+1 > maxPatchBytes {
			return RevisionSnapshot{}, ErrPatchTooLarge
		}
		buf.WriteString(header)
		buf.Write(data)
		buf.WriteByte('\n')
	}

	return buildRevisionSnapshot("", "", relPaths, relPaths, buf.String(), hasBinary), nil
}

func buildRevisionSnapshot(baseSHA, headSHA string, changedPaths, untrackedPaths []string, patch string, hasBinary bool) RevisionSnapshot {
	pSum := sha256.Sum256([]byte(patch))
	patchSHA := "sha256:" + hex.EncodeToString(pSum[:])

	manifest, _ := json.Marshal(struct {
		Version       int      `json:"version"`
		BaseCommitSHA string   `json:"base_commit_sha"`
		HeadSHA       string   `json:"head_sha"`
		ChangedPaths  []string `json:"changed_paths"`
		PatchSHA256   string   `json:"patch_sha256"`
	}{
		Version:       1,
		BaseCommitSHA: strings.TrimSpace(baseSHA),
		HeadSHA:       strings.TrimSpace(headSHA),
		ChangedPaths:  changedPaths,
		PatchSHA256:   patchSHA,
	})
	rSum := sha256.Sum256(manifest)
	revID := "sha256:" + hex.EncodeToString(rSum[:])

	return RevisionSnapshot{
		RevisionID:      revID,
		BaseCommitSHA:   strings.TrimSpace(baseSHA),
		HeadSHA:         strings.TrimSpace(headSHA),
		ChangedPaths:    changedPaths,
		UntrackedPaths:  untrackedPaths,
		Patch:           patch,
		PatchSHA256:     patchSHA,
		PatchBytes:      len(patch),
		HasBinaryChange: hasBinary,
	}
}
