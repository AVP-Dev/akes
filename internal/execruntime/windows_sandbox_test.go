package execruntime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestDockerSandboxFailClosedWhenUnavailable(t *testing.T) {
	if !config.Default().Sandbox.IsRequired() {
		t.Fatal("default config Sandbox.IsRequired must stay true (fail closed)")
	}

	// Empty PATH guarantees docker binary is absent, simulating missing Docker Desktop on Windows.
	t.Setenv("PATH", t.TempDir())

	caps := ProbeCapabilities(context.Background(), ProbeOptions{
		Enabled:         true,
		SandboxRequired: true,
		AllowUnisolated: false,
		SandboxBackend:  string(security.SandboxDocker),
		DataDir:         t.TempDir(),
	})
	if caps.SandboxVerified {
		t.Fatalf("expected SandboxVerified=false when docker is absent, got %+v", caps)
	}
	if caps.ExecutionAvailable {
		t.Fatalf("expected ExecutionAvailable=false (fail-closed) when docker is missing, got %+v", caps)
	}

	// SandboxRunner must refuse execution and return ExecBlocked when docker sandbox is required but unavailable.
	runner := NewSandboxRunner(SandboxRunnerConfig{
		Enabled:         true,
		SandboxRequired: true,
		AllowUnisolated: true, // even if AllowUnisolated is set, SandboxRequired=true wins!
		SandboxBackend:  string(security.SandboxDocker),
		MaxTimeoutSec:   10,
		MaxMemoryMB:     128,
		MaxProcesses:    16,
		DataDir:         t.TempDir(),
		Redactor:        security.NewRedactor(),
	})

	wsRoot := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(wsRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	ws := Workspace{
		ID:       "ws_test",
		UserID:   "usr_test",
		RootPath: wsRoot,
	}
	outcome := runner.Run(context.Background(), ws, "exec_test", ExecuteRequest{
		Language: LangPython,
		Code:     "print('should never run')",
	}, nil)
	if outcome.Status != ExecBlocked {
		t.Fatalf("expected ExecBlocked when docker sandbox unavailable, got status=%s err=%q", outcome.Status, outcome.Error)
	}
}
