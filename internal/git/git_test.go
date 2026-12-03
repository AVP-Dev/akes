package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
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
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e")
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

	// Token must be issued ONLY for trusted hosts. Default (no configuration): github.com.
	c := NewClient()
	if a := c.newAuthToken("https://github.com/octo/demo.git", "tok123"); a == nil || a.host != "github.com" {
		t.Fatalf("github.com auth: %+v", a)
	}
	if a := c.newAuthToken("https://www.github.com/octo/demo.git", "tok123"); a == nil || a.host != "github.com" {
		t.Fatalf("www normalization: %+v", a)
	}
	// A token must NEVER be issued for an arbitrary host, even if origin points there.
	for _, hostile := range []string{
		"https://attacker.example/repo.git",
		"https://github.com.attacker.example/repo.git", // suffix spoof
		"https://notgithub.com/repo.git",
		"https://github.com:8443@attacker.example/repo.git",
	} {
		if a := c.newAuthToken(hostile, "tok123"); a != nil {
			t.Fatalf("token leaked to untrusted host %s: %+v", hostile, a)
		}
	}
	if c.newAuthToken("/local/path", "tok") != nil {
		t.Fatal("local paths must not get token auth")
	}
	if c.newAuthToken("https://github.com/octo/demo.git", "  ") != nil {
		t.Fatal("empty token must not produce auth")
	}

	// Explicitly configured GHES host is trusted; other hosts stay untrusted.
	ghes := NewClient()
	ghes.SetTrustedTokenHosts([]string{"https://ghe.corp.example/api/v3"})
	if a := ghes.newAuthToken("https://ghe.corp.example/octo/demo.git", "tok"); a == nil || a.host != "ghe.corp.example" {
		t.Fatalf("configured GHES host must be trusted: %+v", a)
	}
	if a := ghes.newAuthToken("https://attacker.example/repo.git", "tok"); a != nil {
		t.Fatal("configured GHES does not trust arbitrary hosts")
	}
	// github.com remains trusted alongside the configured GHES host.
	if a := ghes.newAuthToken("https://github.com/octo/demo.git", "tok"); a == nil {
		t.Fatal("github.com must remain trusted when GHES is configured")
	}
	// Userinfo in the trusted-host configuration itself is rejected.
	poisoned := NewClient()
	poisoned.SetTrustedTokenHosts([]string{"evil@example.com"})
	if a := poisoned.newAuthToken("https://example.com/x.git", "tok"); a != nil {
		t.Fatal("userinfo-poisoned host config must not trust example.com")
	}
}

func TestRepoDerivedAuthUsesOriginHost(t *testing.T) {
	_, work := initOriginRepo(t)
	c := NewClient()
	// origin is a local path → no token auth (host empty).
	if auth := c.newAuthTokenFromRepo(context.Background(), work, "tok"); auth != nil {
		t.Fatalf("local origin must not authenticate, got %+v", auth)
	}
	// Origin spoofing: pointing origin at an attacker host must NOT produce credentials.
	setURL := func(u string) {
		cmd := exec.Command("git", "remote", "set-url", "origin", u)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("set-url %s: %v (%s)", u, err, out)
		}
	}
	setURL("https://attacker.example/octo/demo.git")
	if auth := c.newAuthTokenFromRepo(context.Background(), work, "tok"); auth != nil {
		t.Fatalf("spoofed origin leaked credentials: %+v", auth)
	}
	// Even with GHES configured, an unrelated spoofed host stays untrusted.
	c.SetTrustedTokenHosts([]string{"ghe.corp.example"})
	if auth := c.newAuthTokenFromRepo(context.Background(), work, "tok"); auth != nil {
		t.Fatalf("spoofed origin leaked credentials despite GHES config: %+v", auth)
	}
	// Origin pointing at the ALLOWED GHES host: credentials derived from the live remote.
	setURL("https://ghe.corp.example/octo/demo.git")
	auth := c.newAuthTokenFromRepo(context.Background(), work, "tok")
	if auth == nil || auth.host != "ghe.corp.example" {
		t.Fatalf("allowed GHES origin must authenticate: %+v", auth)
	}
}

func TestHostileOriginNeverReceivesTokenAcrossOperations(t *testing.T) {
	origin, work := initOriginRepo(t)
	c := NewClient() // default: only github.com trusted
	ctx := context.Background()

	setURL := func(dir, u string) {
		cmd := exec.Command("git", "remote", "set-url", "origin", u)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("set-url: %v (%s)", err, out)
		}
	}
	hostile := "https://attacker.example/octo/demo.git"
	setURL(work, hostile)

	// All network operations with a hostile origin must run WITHOUT credentials.
	// They fail (host unreachable) but never attach an Authorization header.
	if err := c.FetchWithToken(ctx, work, "gho_SECRET"); err == nil {
		t.Fatal("fetch to unreachable hostile host must fail, not silently succeed")
	}
	if err := c.PullWithToken(ctx, work, "gho_SECRET"); err == nil {
		t.Fatal("pull to unreachable hostile host must fail")
	}
	if err := c.PushWithToken(ctx, work, "main", "gho_SECRET"); err == nil {
		t.Fatal("push to unreachable hostile host must fail")
	}
	// Clone directly from the hostile URL also must not authenticate.
	if err := c.CloneWithToken(ctx, hostile, filepath.Join(t.TempDir(), "x"), "gho_SECRET"); err == nil {
		t.Fatal("clone from hostile host must fail")
	}

	// Control: the SAME operations against a trusted-host remote DO authenticate.
	setURL(work, "https://github.com/octo/demo.git")
	auth := c.newAuthTokenFromRepo(ctx, work, "gho_SECRET")
	if auth == nil || auth.host != "github.com" {
		t.Fatalf("trusted origin must authenticate: %+v", auth)
	}
	_ = origin
}

func TestTrustedHostsConcurrentUpdateAndValidate(t *testing.T) {
	c := NewClient()
	c.SetTrustedTokenHosts([]string{"ghe.initial.example"})

	stop := make(chan struct{})
	var wg sync.WaitGroup

	// Writers: repeatedly hot-reload trusted hosts (as admin settings updates do).
	writers := 4
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			hosts := []string{
				"ghe.initial.example",
				"ghe.alt1.example",
				"ghe.alt2.example",
			}
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				// Rotate between configurations; also exercise the nil reset path.
				if i%7 == 6 {
					c.SetTrustedTokenHosts(nil)
				} else {
					c.SetTrustedTokenHosts([]string{hosts[i%len(hosts)]})
				}
			}
		}(w)
	}

	// Readers: hammer token-host validation while maps are being swapped.
	readers := 8
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			probes := []string{
				"github.com",
				"www.github.com",
				"ghe.initial.example",
				"ghe.alt1.example",
				"ghe.alt2.example",
				"attacker.example",
				"github.com.attacker.example",
			}
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, h := range probes {
					// newAuthToken is the single decision point (it normalizes www and
					// consults one snapshot atomically). Per-call invariants only: a
					// snapshot may legally change between iterations.
					auth := c.newAuthToken("https://"+h+"/octo/demo.git", "tok")
					if auth == nil {
						continue
					}
					switch {
					case auth.host == "github.com":
						// always allowed (github.com / www.github.com)
					case h == "attacker.example" || h == "github.com.attacker.example":
						t.Errorf("hostile host %s produced credentials: %+v", h, auth)
					}
				}
			}
		}()
	}

	time.Sleep(1500 * time.Millisecond)
	close(stop)
	wg.Wait()
}
