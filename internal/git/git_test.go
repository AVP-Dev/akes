package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initOriginRepo(t *testing.T) (origin, work string) {
	t.Helper()
	base := t.TempDir()
	origin = filepath.Join(base, "origin")
	work = filepath.Join(base, "work")
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("", "init", "-b", "main", origin)
	if err := os.WriteFile(filepath.Join(origin, "f.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(origin, "add", ".")
	run(origin, "commit", "-m", "one")
	if out, err := exec.Command("git", "clone", origin, work).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v (%s)", err, out)
	}
	return origin, work
}

func TestFetchWithTokenPullsPrivateRemoteUpdates(t *testing.T) {
	origin, work := initOriginRepo(t)
	c := NewClient()
	ctx := context.Background()

	// Advance origin.
	if err := os.WriteFile(filepath.Join(origin, "f.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("add", ".")
	run("commit", "-m", "two")

	// Fetch with token must see the update (local file remote; token ignored but path exercised).
	if err := c.FetchWithToken(ctx, work, "gho_testtoken"); err != nil {
		t.Fatalf("FetchWithToken: %v", err)
	}
	st, err := c.Status(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if st.Behind != 1 {
		t.Fatalf("expected behind=1 after fetch, got %+v", st)
	}
	if err := c.PullWithToken(ctx, work, "gho_testtoken"); err != nil {
		t.Fatalf("PullWithToken: %v", err)
	}
	st, err = c.Status(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	if st.Behind != 0 {
		t.Fatalf("expected behind=0 after pull, got %+v", st)
	}
	b, err := os.ReadFile(filepath.Join(work, "f.txt"))
	if err != nil || string(b) != "v2" {
		t.Fatalf("fast-forward content: %q err=%v", b, err)
	}
}

func TestTokenExtraHeaderScopedToRemoteHost(t *testing.T) {
	// GHES host support: credentials derive from the remote host, not hardcoded github.com.
	if got := httpHostFromRemote("https://ghe.example.com/octo/demo.git"); got != "ghe.example.com" {
		t.Fatalf("GHES host: %q", got)
	}
	if got := httpHostFromRemote("https://github.com/octo/demo.git"); got != "github.com" {
		t.Fatalf("github host: %q", got)
	}
	if got := httpHostFromRemote("https://www.github.com/octo/demo.git"); got != "github.com" {
		t.Fatalf("www normalization: %q", got)
	}
	if got := httpHostFromRemote("https://user:pass@github.com/octo/demo.git"); got != "" {
		t.Fatalf("credential URLs must be rejected: %q", got)
	}
	if got := httpHostFromRemote("git@github.com:octo/demo.git"); got != "" {
		t.Fatalf("SSH remote: %q", got)
	}
	if got := httpHostFromRemote("/local/path.git"); got != "" {
		t.Fatalf("local path: %q", got)
	}

	a := newAuthToken("https://ghe.example.com/octo/demo.git", "tok123")
	if a == nil || a.host != "ghe.example.com" || a.user != "x-access-token" {
		t.Fatalf("auth: %+v", a)
	}
	if newAuthToken("/local/path", "tok") != nil {
		t.Fatal("local paths must not get token auth")
	}
	if newAuthToken("https://github.com/octo/demo.git", "  ") != nil {
		t.Fatal("empty token must not produce auth")
	}
}

func TestRepoDerivedAuthUsesOriginHost(t *testing.T) {
	_, work := initOriginRepo(t)
	c := NewClient()
	// origin is a local path → no token auth (host empty).
	if auth := c.newAuthTokenFromRepo(context.Background(), work, "tok"); auth != nil {
		t.Fatalf("local origin must not authenticate, got %+v", auth)
	}
	// Point origin at an HTTPS GHES URL and verify host derivation from the live remote.
	cmd := exec.Command("git", "remote", "set-url", "origin", "https://ghe.corp.invalid/octo/demo.git")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("set-url: %v (%s)", err, out)
	}
	auth := c.newAuthTokenFromRepo(context.Background(), work, "tok")
	if auth == nil || auth.host != "ghe.corp.invalid" {
		t.Fatalf("derived auth: %+v", auth)
	}
	if !strings.Contains(auth.host, "ghe.corp") {
		t.Fatalf("unexpected host %q", auth.host)
	}
}
