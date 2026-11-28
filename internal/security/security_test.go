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
