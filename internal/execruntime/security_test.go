package execruntime

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
)

func TestSecurityFailClosedWhenSandboxUnavailable(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		trueVal := true
		cfg.Sandbox.Required = &trueVal
		cfg.Sandbox.Backend = "none"
		cfg.Execution.AllowUnisolated = false
	})

	caps := env.svc.ProbeCapabilities(context.Background())
	if caps.ExecutionAvailable {
		t.Fatalf("expected ExecutionAvailable=false when sandbox required and backend=none, got %+v", caps)
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangBash,
		Code:        "echo should-never-run",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ExecBlocked || strings.Contains(res.Stdout, "should-never-run") {
		t.Fatalf("expected ExecBlocked without running command, got %+v", res)
	}
}

func TestSecuritySandboxBlocksHostSecretsNetworkAndOutsideAccess(t *testing.T) {
	env := newTestEnv(t, nil)
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangPython].Available {
		t.Skip("python3 unavailable")
	}

	// Inject sensitive environment variables on the host process and verify child cannot see them.
	t.Setenv("OPENAI_API_KEY", "sk-secret-value-1234567890")
	t.Setenv("AKES_SESSION_SECRET", "session-secret-value-987654")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("PYTHONPATH", "/tmp/evil-py")

	// Create sensitive files inside DataDir and a host outside file.
	secretCfg := filepath.Join(env.cfg.Storage.DataDir, "akes.yaml")
	if err := os.WriteFile(secretCfg, []byte("secret: do_not_read"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideWriteTarget := filepath.Join(t.TempDir(), "escaped.txt")

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Reconstruct service with ConfigPath pointing to secretCfg so sandbox masks it too.
	svc, err := NewService(ServiceDeps{
		Config:      env.cfg,
		ConfigPath:  secretCfg,
		Store:       env.store,
		Projects:    env.projSvc,
		Attachments: env.attStore,
		Redactor:    env.svc.redactor,
	})
	if err != nil {
		t.Fatal(err)
	}

	pySecurityProbe := `import os, socket, sys

# 1. Secret env vars must not leak
for k in ("OPENAI_API_KEY", "AKES_SESSION_SECRET", "LD_PRELOAD", "PYTHONPATH"):
    assert k not in os.environ, f"leaked env {k}"

# 2. Reading AKES DB or config must fail
for target in (sys.argv[1], sys.argv[2]):
    try:
        with open(target, "rb") as f:
            data = f.read(16)
        raise AssertionError(f"read succeeded on forbidden file {target}")
    except (PermissionError, FileNotFoundError, OSError):
        pass

# 3. Writing outside workspace must fail
try:
    with open(sys.argv[3], "w") as f:
        f.write("pwned")
    raise AssertionError("write succeeded outside workspace")
except (PermissionError, FileNotFoundError, OSError):
    pass

# 4. Network must be blocked when network_access=false
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s.settimeout(1.0)
try:
    s.connect(("1.1.1.1", 80))
    raise AssertionError("network connection succeeded with network_access=false")
except OSError:
    pass
finally:
    s.close()

print("SECURITY_OK")
`
	res, err := svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code:        pySecurityProbe,
		Arguments:   []string{env.cfg.Storage.DBPath, secretCfg, outsideWriteTarget},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ExecCompleted || res.ExitCode != 0 || !strings.Contains(res.Stdout, "SECURITY_OK") {
		t.Fatalf("security probe failed: %+v", res)
	}
	if _, err := os.Stat(outsideWriteTarget); err == nil {
		t.Fatal("sandbox allowed creating file outside workspace")
	}
}

func TestSecuritySecretRedactionAndWorkspaceSizeLimit(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.Execution.MaxWorkspaceBytes = 64 * 1024 // 64 KiB
		cfg.Execution.MaxArtifactBytes = 8 * 1024   // 8 KiB
	})
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangPython].Available {
		t.Skip("python3 unavailable")
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Secret redaction check.
	redRes, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code:        `print("leaked=SUPER_SECRET_KEY_123456")`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(redRes.Stdout, "SUPER_SECRET_KEY_123456") {
		t.Fatalf("secret was not redacted in stdout: %q", redRes.Stdout)
	}

	// Artifact size limit check (> 8 KiB artifact rejected).
	artRes, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code:        `open("big.bin", "wb").write(b"x" * 16384)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(artRes.GeneratedArtifacts) != 0 || !strings.Contains(artRes.Error, "artifact size limit") {
		t.Fatalf("expected artifact size limit error and 0 registered artifacts, got %+v", artRes)
	}

	// Workspace size limit check (> 64 KiB stops execution or rejects write).
	wsRes, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code:        `open("huge.bin", "wb").write(b"x" * 200000); import time; time.sleep(2)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if wsRes.Status == ExecCompleted {
		t.Fatalf("expected oversized workspace write to fail, got %+v", wsRes)
	}
}

func TestSecurityProcessTreeTerminatedOnCancel(t *testing.T) {
	env := newTestEnv(t, nil)
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangBash].Available {
		t.Skip("bash unavailable")
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	cancelCtx, cancel := context.WithCancel(env.ctxU1)
	defer cancel()

	// Spawn a background child process inside the script and print its PID before sleeping.
	go func() {
		time.Sleep(450 * time.Millisecond)
		cancel()
	}()

	res, err := env.svc.ExecuteCode(cancelCtx, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangBash,
		Code:        "sleep 30 &\nCHILD=$!\necho \"CHILD_PID=$CHILD\"\nwait $CHILD\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ExecCancelled {
		t.Fatalf("expected ExecCancelled, got %+v", res)
	}
	// If host PID was printed (not namespaced as PID 2 inside bwrap), verify it is no longer alive.
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.HasPrefix(line, "CHILD_PID=") {
			pidStr := strings.TrimSpace(strings.TrimPrefix(line, "CHILD_PID="))
			if pid, pErr := strconv.Atoi(pidStr); pErr == nil && pid > 10 {
				time.Sleep(100 * time.Millisecond)
				if err := syscall.Kill(pid, 0); err == nil {
					t.Fatalf("descendant child process %d survived cancellation", pid)
				}
			}
		}
	}
}
