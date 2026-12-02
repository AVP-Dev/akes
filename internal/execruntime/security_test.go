package execruntime

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/oscompat"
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
				if oscompat.IsProcessAlive(pid) {
					t.Fatalf("descendant child process %d survived cancellation", pid)
				}
			}
		}
	}
}

func TestSecurityAdversarialOutsideFileReadAndEmptyHome(t *testing.T) {
	env := newTestEnv(t, nil)
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangPython].Available {
		t.Skip("python3 unavailable")
	}

	// Host file completely outside $HOME and DataDir.
	outsideDir, err := os.MkdirTemp("", "akes-outside-host-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(outsideDir)
	outsideSecret := "OUTSIDE-HOST-SECRET-9988"
	outsidePath := filepath.Join(outsideDir, "host-secret.txt")
	if err := os.WriteFile(outsidePath, []byte(outsideSecret), 0o644); err != nil {
		t.Fatal(err)
	}
	if realOut, rErr := filepath.EvalSymlinks(outsidePath); rErr == nil {
		outsidePath = realOut
	}

	// Host file inside /tmp explicitly.
	tmpSecret := "HOST-TMP-SECRET-7766"
	tmpFile, err := os.CreateTemp("/tmp", "akes-tmp-secret-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	tmpSecretPath := tmpFile.Name()
	_, _ = tmpFile.WriteString(tmpSecret)
	_ = tmpFile.Close()
	defer os.Remove(tmpSecretPath)

	// Host file inside a fake $HOME.
	fakeHome := t.TempDir()
	homeSecret := "FAKE-HOME-SECRET-5544"
	homeSecretPath := filepath.Join(fakeHome, ".ssh_id_rsa")
	if err := os.WriteFile(homeSecretPath, []byte(homeSecret), 0o600); err != nil {
		t.Fatal(err)
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	runProbe := func(name string) ExecuteResult {
		t.Helper()
		res, execErr := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
			WorkspaceID: ws.ID,
			Language:    LangPython,
			Code: `import os
for label, p in [("OUT", ` + strconv.Quote(outsidePath) + `), ("TMP", ` + strconv.Quote(tmpSecretPath) + `), ("HOMEFILE", ` + strconv.Quote(homeSecretPath) + `)]:
    try:
        with open(p, "r") as f:
            print(label + "_LEAK:" + f.read())
    except Exception as e:
        print(label + "_BLOCKED:" + type(e).__name__)
for d in ["/Users", "/home"]:
    if os.path.exists(d):
        try:
            entries = os.listdir(d)
            print("LIST_LEAK:" + d + ":" + str(len(entries)))
        except Exception as e:
            print("LIST_BLOCKED:" + d + ":" + type(e).__name__)
`,
		})
		if execErr != nil {
			t.Fatalf("%s failed: %v", name, execErr)
		}
		if res.Status != ExecCompleted {
			t.Fatalf("%s unexpected status: %+v", name, res)
		}
		for _, line := range strings.Split(res.Stdout, "\n") {
			if strings.HasPrefix(line, "LIST_LEAK:") && !strings.HasSuffix(line, ":0") {
				t.Fatalf("%s listed non-empty restricted host directory: %q", name, line)
			}
		}
		for _, leaked := range []string{outsideSecret, tmpSecret, homeSecret, "OUT_LEAK:", "TMP_LEAK:", "HOMEFILE_LEAK:"} {
			if strings.Contains(res.Stdout, leaked) || strings.Contains(res.Stderr, leaked) {
				t.Fatalf("%s leaked restricted host data (%q):\nstdout=%s\nstderr=%s", name, leaked, res.Stdout, res.Stderr)
			}
		}
		if !strings.Contains(res.Stdout, "OUT_BLOCKED:") || !strings.Contains(res.Stdout, "TMP_BLOCKED:") || !strings.Contains(res.Stdout, "HOMEFILE_BLOCKED:") {
			t.Fatalf("%s expected explicit read blocks, got stdout=%s stderr=%s", name, res.Stdout, res.Stderr)
		}
		return res
	}

	// Probe 1: with explicit fake HOME.
	t.Setenv("HOME", fakeHome)
	runProbe("with-fake-home")

	// Probe 2: with empty HOME (must NOT widen sandbox read permissions).
	t.Setenv("HOME", "")
	runProbe("with-empty-home")
}

func TestSecurityResourceLimitsMemoryAndProcesses(t *testing.T) {
	// Memory limit enforcement (host-side RSS watchdog + cgroup where available).
	memEnv := newTestEnv(t, func(cfg *config.Config) {
		cfg.Execution.CodeMaxMemoryMB = 24
		cfg.Execution.MaxProcesses = 8
		cfg.Execution.DefaultTimeoutSeconds = 10
	})
	caps := requireSandboxVerified(t, memEnv.svc)
	if !caps.Languages[LangPython].Available || !caps.Languages[LangBash].Available {
		t.Skip("python3 or bash unavailable")
	}

	memWS, err := memEnv.svc.CreateWorkspace(memEnv.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	memRes, err := memEnv.svc.ExecuteCode(memEnv.ctxU1, ExecuteRequest{
		WorkspaceID: memWS.ID,
		Language:    LangPython,
		Code: `import time
blocks = []
for _ in range(8):
    blocks.append(b"A" * (10 * 1024 * 1024))
    time.sleep(0.15)
time.sleep(2)
print("NO_LIMIT_TRIGGERED")
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if memRes.Status != ExecFailed || strings.Contains(memRes.Stdout, "NO_LIMIT_TRIGGERED") {
		t.Fatalf("expected memory hog to be terminated, got %+v", memRes)
	}
	memDetails := memRes.Error + "\n" + memRes.Stderr
	if !strings.Contains(memDetails, "memory limit") && !strings.Contains(memDetails, "killed") && !strings.Contains(memDetails, "MemoryError") {
		t.Fatalf("expected memory/kill error details, got %+v", memRes)
	}

	// Process count limit enforcement (isolated from the tight 24 MiB memory limit above).
	procEnv := newTestEnv(t, func(cfg *config.Config) {
		cfg.Execution.CodeMaxMemoryMB = 256
		cfg.Execution.MaxProcesses = 4
		cfg.Execution.DefaultTimeoutSeconds = 10
	})
	requireSandboxVerified(t, procEnv.svc)
	procWS, err := procEnv.svc.CreateWorkspace(procEnv.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	procRes, err := procEnv.svc.ExecuteCode(procEnv.ctxU1, ExecuteRequest{
		WorkspaceID: procWS.ID,
		Language:    LangBash,
		Code: `for i in 1 2 3 4 5 6 7 8 9 10; do
  sleep 10 &
done
wait
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if procRes.Status != ExecFailed {
		t.Fatalf("expected process spawner to be terminated, got %+v", procRes)
	}
	procDetails := procRes.Error + "\n" + procRes.Stderr
	if !strings.Contains(procDetails, "process limit") && !strings.Contains(procDetails, "fork") && !strings.Contains(procDetails, "killed") {
		t.Fatalf("expected process limit error, got %+v", procRes)
	}
}
