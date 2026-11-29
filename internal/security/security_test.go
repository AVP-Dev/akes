package security

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPasswordHashAndVerify(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("expected short password to fail")
	}
	hash, err := HashPassword("strong-pass-123")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if !VerifyPassword("strong-pass-123", hash) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("wrong-pass-123", hash) {
		t.Fatal("expected invalid password to fail")
	}
}

func TestCSRFAndRateLimiter(t *testing.T) {
	token := ComputeCSRFToken("sess_abc", "server_secret_xyz")
	if !VerifyCSRFToken(token, "sess_abc", "server_secret_xyz") {
		t.Fatal("expected CSRF token to verify")
	}
	if VerifyCSRFToken(token, "sess_other", "server_secret_xyz") {
		t.Fatal("expected CSRF token for wrong session to fail")
	}

	lim := NewLoginLimiter(3, 60)
	for i := 0; i < 3; i++ {
		if !lim.Allow("127.0.0.1") {
			t.Fatalf("expected attempt %d to be allowed", i)
		}
		lim.RecordFailure("127.0.0.1")
	}
	if lim.Allow("127.0.0.1") {
		t.Fatal("expected 4th attempt to be blocked by rate limiter")
	}
	lim.Reset("127.0.0.1")
	if !lim.Allow("127.0.0.1") {
		t.Fatal("expected reset to allow attempts again")
	}
}

func TestRedactor(t *testing.T) {
	r := NewRedactor("my-custom-secret-value")
	raw := "key=my-custom-secret-value nvapi-abcdefghijklmnop1234 ghp_12345678901234567890123456 Authorization: Bearer token123456789"
	redacted := r.Redact(raw)
	for _, forbidden := range []string{"my-custom-secret-value", "nvapi-abcdefghijklmnop1234", "ghp_12345678901234567890123456", "token123456789"} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("secret leaked in redacted output: %q -> %q", forbidden, redacted)
		}
	}
}

func TestSafeJoinAndSensitivePaths(t *testing.T) {
	root := t.TempDir()
	okFile := filepath.Join(root, "src", "main.go")
	if err := os.MkdirAll(filepath.Dir(okFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(okFile, []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, err := SafeJoin(root, "src/main.go"); err != nil || !strings.HasSuffix(got, filepath.Join("src", "main.go")) {
		t.Fatalf("expected valid safe join, got %q err=%v", got, err)
	}
	if _, err := SafeJoin(root, "../../etc/passwd"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := SafeJoin(root, "/etc/passwd"); err == nil {
		t.Fatal("expected absolute path to be rejected")
	}

	if !IsSensitivePath(".env") || !IsSensitivePath("config/id_rsa") || !IsSensitivePath(".git/config") || !IsSensitivePath(".GIT/config") || !IsSensitivePath(".Env") {
		t.Fatal("expected sensitive paths to be detected (case-insensitive)")
	}
	if IsSensitivePath(".env.example") || IsSensitivePath("internal/auth.go") {
		t.Fatal("expected safe paths not to be flagged as sensitive")
	}

	// Symlinked directory pointing outside root must reject nonexistent child paths too.
	outside := t.TempDir()
	linkDir := filepath.Join(root, "escape_dir")
	if err := os.Symlink(outside, linkDir); err == nil {
		if _, err := SafeJoin(root, "escape_dir/new_secret.txt"); err == nil {
			t.Fatal("expected symlink escape to nonexistent file to be rejected")
		}
	}
}

func TestSandboxFailClosedByDefault(t *testing.T) {
	ws := t.TempDir()
	_, err := WrapCommand(SandboxSpec{
		Mode:              "none",
		AllowUnisolated:   false,
		ExplicitTaskAllow: false,
		WorkspaceDir:      ws,
	}, "echo", []string{"hi"})
	if err != ErrSandboxUnavailable {
		t.Fatalf("expected ErrSandboxUnavailable when unisolated disabled, got %v", err)
	}

	// Even if AllowUnisolated is true in config, task without ExplicitTaskAllow must be blocked.
	_, err = WrapCommand(SandboxSpec{
		Mode:              "none",
		AllowUnisolated:   true,
		ExplicitTaskAllow: false,
		WorkspaceDir:      ws,
	}, "echo", []string{"hi"})
	if err != ErrSandboxUnavailable {
		t.Fatalf("expected ErrSandboxUnavailable without explicit task approval, got %v", err)
	}

	res, err := WrapCommand(SandboxSpec{
		Mode:              "none",
		AllowUnisolated:   true,
		ExplicitTaskAllow: true,
		WorkspaceDir:      ws,
	}, "echo", []string{"hi"})
	if err != nil {
		t.Fatalf("expected unisolated mode to succeed when both config and task allow it: %v", err)
	}
	res.Cleanup()
}

func TestSandboxSeatbeltBlocksOutsideWriteAndDataDirRead(t *testing.T) {
	if runtime.GOOS != "darwin" || DetectSandbox("sandbox-exec") != SandboxSandboxExec {
		t.Skip("sandbox-exec only available on macOS")
	}
	dataDir := t.TempDir()
	ws := filepath.Join(dataDir, "workspaces", "tsk_1")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	secretDB := filepath.Join(dataDir, "akes.db")
	if err := os.WriteFile(secretDB, []byte("secret-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")

	// Writing inside workspace succeeds; reading secretDB or writing outside fails.
	sb, err := WrapCommand(SandboxSpec{
		Mode:         "sandbox-exec",
		WorkspaceDir: ws,
		DataDir:      dataDir,
		AllowNetwork: false,
	}, "sh", []string{"-c", "echo ok > " + filepath.Join(ws, "ok.txt") + " && (cat " + secretDB + " >/dev/null 2>&1 && exit 2 || true) && (touch " + outsideFile + " >/dev/null 2>&1 && exit 3 || true)"})
	if err != nil {
		t.Fatalf("WrapCommand failed: %v", err)
	}
	defer sb.Cleanup()
	cmd := exec.Command(sb.Binary, sb.Args...)
	cmd.Env = sb.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandbox-exec enforcement failed: %v (%s)", err, out)
	}
	if _, err := os.Stat(outsideFile); err == nil {
		t.Fatal("sandbox allowed writing outside workspace")
	}
}

func TestSandboxIsolatedHomeAndWorkingDir(t *testing.T) {
	ws := t.TempDir()
	subDir := filepath.Join(ws, "sub", "pkg")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	symEscape := filepath.Join(ws, "escape_link")
	if err := os.Symlink(outside, symEscape); err != nil {
		t.Fatal(err)
	}

	// WorkingDir validation: root, nested, escape, symlink escape
	if res, err := WrapCommand(SandboxSpec{Mode: "none", AllowUnisolated: true, ExplicitTaskAllow: true, WorkspaceDir: ws, WorkingDir: "."}, "true", nil); err != nil {
		t.Fatalf("root WorkingDir failed: %v", err)
	} else {
		res.Cleanup()
	}
	if res, err := WrapCommand(SandboxSpec{Mode: "none", AllowUnisolated: true, ExplicitTaskAllow: true, WorkspaceDir: ws, WorkingDir: "sub/pkg"}, "true", nil); err != nil {
		t.Fatalf("nested WorkingDir failed: %v", err)
	} else {
		if !strings.HasSuffix(res.WorkDir, filepath.Join("sub", "pkg")) {
			t.Fatalf("unexpected WorkDir: %s", res.WorkDir)
		}
		res.Cleanup()
	}
	if _, err := WrapCommand(SandboxSpec{Mode: "none", AllowUnisolated: true, ExplicitTaskAllow: true, WorkspaceDir: ws, WorkingDir: "../outside"}, "true", nil); err == nil {
		t.Fatal("expected traversal WorkingDir to fail")
	}
	if _, err := WrapCommand(SandboxSpec{Mode: "none", AllowUnisolated: true, ExplicitTaskAllow: true, WorkspaceDir: ws, WorkingDir: "escape_link"}, "true", nil); err == nil {
		t.Fatal("expected symlink escape WorkingDir to fail")
	}

	// Isolated HOME and credential isolation on macOS sandbox-exec
	if runtime.GOOS == "darwin" && DetectSandbox("sandbox-exec") == SandboxSandboxExec {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		npmCfg := "//registry.npmjs.org/:_auth" + "Token=SYNTHETIC_NPM"
		if err := os.WriteFile(filepath.Join(fakeHome, ".npmrc"), []byte(npmCfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(fakeHome, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fakeHome, ".codex", "auth.json"), []byte(`{"token":"SYNTHETIC_CODEX"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(fakeHome, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fakeHome, ".claude", "creds.json"), []byte(`{"token":"SYNTHETIC_CLAUDE"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		// Native / ProjectCheck (AllowedHomePaths=nil) must NOT read .npmrc, .codex, or .claude, and HOME must not be fakeHome
		sbNative, err := WrapCommand(SandboxSpec{
			Mode:         "sandbox-exec",
			WorkspaceDir: ws,
			WorkingDir:   "sub/pkg",
		}, "sh", []string{"-c", "test \"$HOME\" != \"" + fakeHome + "\" && (cat " + filepath.Join(fakeHome, ".npmrc") + " >/dev/null 2>&1 && exit 2 || true) && (cat " + filepath.Join(fakeHome, ".codex", "auth.json") + " >/dev/null 2>&1 && exit 3 || true)"})
		if err != nil {
			t.Fatalf("WrapCommand sandbox-exec failed: %v", err)
		}
		defer sbNative.Cleanup()
		cmd := exec.Command(sbNative.Binary, sbNative.Args...)
		cmd.Dir = sbNative.WorkDir
		cmd.Env = sbNative.Env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated HOME check failed: %v (%s)", err, out)
		}

		// Without UserCLIHome, host $HOME/.codex/auth.json must NEVER be inherited
		sbNoUser, err := WrapCommand(SandboxSpec{
			Mode:             "sandbox-exec",
			WorkspaceDir:     ws,
			AllowedHomePaths: []string{".codex"},
		}, "sh", []string{"-c", "test ! -f \"$HOME/.codex/auth.json\""})
		if err != nil {
			t.Fatalf("WrapCommand no-user failed: %v", err)
		}
		cmdNoUser := exec.Command(sbNoUser.Binary, sbNoUser.Args...)
		cmdNoUser.Dir = sbNoUser.WorkDir
		cmdNoUser.Env = sbNoUser.Env
		if out, err := cmdNoUser.CombinedOutput(); err != nil {
			sbNoUser.Cleanup()
			t.Fatalf("host HOME must not be inherited when UserCLIHome is empty: %v (%s)", err, out)
		}
		sbNoUser.Cleanup()

		// Codex CLI with UserCLIHome + AllowedHomePaths=[".codex"] can read $HOME/.codex/auth.json, but STILL cannot read .claude or .npmrc
		sbCodex, err := WrapCommand(SandboxSpec{
			Mode:             "sandbox-exec",
			WorkspaceDir:     ws,
			UserCLIHome:      fakeHome,
			AllowedHomePaths: []string{".codex"},
		}, "sh", []string{"-c", "cat \"$HOME/.codex/auth.json\" >/dev/null && (cat " + filepath.Join(fakeHome, ".claude", "creds.json") + " >/dev/null 2>&1 && exit 2 || true) && (cat " + filepath.Join(fakeHome, ".npmrc") + " >/dev/null 2>&1 && exit 3 || true)"})
		if err != nil {
			t.Fatalf("WrapCommand codex failed: %v", err)
		}
		defer sbCodex.Cleanup()
		cmd2 := exec.Command(sbCodex.Binary, sbCodex.Args...)
		cmd2.Dir = sbCodex.WorkDir
		cmd2.Env = sbCodex.Env
		if out, err := cmd2.CombinedOutput(); err != nil {
			t.Fatalf("codex isolated auth check failed: %v (%s)", err, out)
		}
	}
}
