package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main")
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "del.txt"), []byte("gone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial")
	return dir, run("rev-parse", "HEAD")
}

func TestCaptureRevisionSnapshotDeterminismChangesAndCap(t *testing.T) {
	ctx := context.Background()
	cli := NewClient()
	dir, baseSHA := initTestRepo(t)

	// 1. Clean repo produces empty changed paths and deterministic ID.
	s0, err := cli.CaptureRevisionSnapshot(ctx, dir, baseSHA, DefaultMaxPatchBytes)
	if err != nil {
		t.Fatalf("clean snapshot failed: %v", err)
	}
	if len(s0.ChangedPaths) != 0 || !strings.HasPrefix(s0.RevisionID, "sha256:") {
		t.Fatalf("unexpected clean snapshot: %+v", s0)
	}

	// 2. Include unstaged, staged, deleted, and untracked changes.
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "pkg", "del.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "new.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Stage one new file as well.
	if err := os.WriteFile(filepath.Join(dir, "pkg", "staged.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", "pkg/staged.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v (%s)", err, out)
	}

	s1, err := cli.CaptureRevisionSnapshot(ctx, dir, baseSHA, DefaultMaxPatchBytes)
	if err != nil {
		t.Fatalf("dirty snapshot failed: %v", err)
	}
	s2, err := cli.CaptureRevisionSnapshot(ctx, dir, baseSHA, DefaultMaxPatchBytes)
	if err != nil {
		t.Fatalf("repeat snapshot failed: %v", err)
	}
	if s1.RevisionID != s2.RevisionID || s1.PatchSHA256 != s2.PatchSHA256 {
		t.Fatalf("revision snapshot not deterministic: %s vs %s", s1.RevisionID, s2.RevisionID)
	}
	if len(s1.ChangedPaths) != 4 {
		t.Fatalf("expected 4 changed paths (modified, deleted, staged, untracked), got %v", s1.ChangedPaths)
	}
	if !strings.Contains(s1.Patch, "untracked") || !strings.Contains(s1.Patch, "staged") {
		t.Fatalf("patch missing untracked or staged content:\n%s", s1.Patch)
	}

	// 3. Tiny content edit changes RevisionID.
	if err := os.WriteFile(filepath.Join(dir, "pkg", "new.txt"), []byte("untracked-v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s3, err := cli.CaptureRevisionSnapshot(ctx, dir, baseSHA, DefaultMaxPatchBytes)
	if err != nil {
		t.Fatal(err)
	}
	if s3.RevisionID == s1.RevisionID {
		t.Fatalf("expected RevisionID to change when file content mutated")
	}

	// 4. Fail closed when patch size exceeds limit (never issue truncated revision ID).
	_, err = cli.CaptureRevisionSnapshot(ctx, dir, baseSHA, 20)
	if !errors.Is(err, ErrPatchTooLarge) {
		t.Fatalf("expected ErrPatchTooLarge when exceeding max bytes, got %v", err)
	}
}

func TestCommitAllFallbackIdentityWithoutGlobalConfig(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		if prev, ok := os.LookupEnv(key); ok {
			t.Cleanup(func() { _ = os.Setenv(key, prev) })
		} else {
			t.Cleanup(func() { _ = os.Unsetenv(key) })
		}
		_ = os.Unsetenv(key)
	}

	ctx := context.Background()
	cli := NewClient()
	dir, _ := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.txt"), []byte("updated-without-global-gitconfig\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sha, err := cli.CommitAll(ctx, dir, "feat: commit with fallback identity")
	if err != nil {
		t.Fatalf("expected CommitAll to succeed without global/local user.name: %v", err)
	}
	if strings.TrimSpace(sha) == "" {
		t.Fatalf("expected non-empty commit SHA")
	}
	logEntries, err := cli.Log(ctx, dir, "", 1)
	if err != nil || len(logEntries) != 1 {
		t.Fatalf("expected 1 git log entry, got %v (err=%v)", logEntries, err)
	}
	if logEntries[0].Author != "AKES" {
		t.Fatalf("expected fallback author AKES, got %q", logEntries[0].Author)
	}
}
