package agents

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseStructuredLineAndAuthClassification(t *testing.T) {
	ev, ok := ParseStructuredLine("codex", `{"type":"thread.started","thread_id":"thr_123","message":"ready"}`)
	if !ok || ev.SessionID != "thr_123" || ev.EventType != "agent_progress" {
		t.Fatalf("unexpected parsed codex event: %+v ok=%v", ev, ok)
	}

	evAuth, ok := ParseStructuredLine("claude", `{"type":"error","error":"Authentication required: please run /login"}`)
	if !ok || !evAuth.IsAuthFailure || evAuth.EventType != "agent_error" {
		t.Fatalf("expected auth failure classified as agent_error, got %+v ok=%v", evAuth, ok)
	}

	evRate, ok := ParseStructuredLine("agy", `HTTP status 429: too many requests`)
	if !ok || !evRate.IsRateLimit || evRate.EventType != "agent_error" {
		t.Fatalf("expected rate limit classified as agent_error, got %+v ok=%v", evRate, ok)
	}
}

func TestClaudeAdapterBuildCommandAndResumeMatrix(t *testing.T) {
	ad := ClaudeAdapter{Binary: "sh"}
	if err := ad.ValidateConfiguration(); err != nil {
		t.Fatalf("expected sh-backed mock ClaudeAdapter to validate: %v", err)
	}
	spec, err := ad.BuildCommand(LaunchRequest{
		WorkspaceDir: t.TempDir(),
		Prompt:       "fix bug",
		Model:        "claude-sonnet",
		SessionID:    "sess_99",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(spec.Args, " ")
	if !strings.Contains(joined, "--output-format json") || !strings.Contains(joined, "--resume sess_99") || !strings.Contains(joined, "--model claude-sonnet") {
		t.Fatalf("unexpected claude launch args: %s", joined)
	}

	st := ad.Detect(context.Background())
	if st.Matrix.CapabilitiesVerified {
		t.Fatalf("expected sh without claude --help flags to report CapabilitiesVerified=false, got %+v", st.Matrix)
	}

	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "claude")
	payload := "#!/bin/sh\necho 'claude 2.1.0 --print --output-format --permission-mode --resume'\n"
	if runtime.GOOS == "windows" {
		fakeBin = filepath.Join(binDir, "claude.cmd")
		payload = "@echo off\r\necho claude 2.1.0 --print --output-format --permission-mode --resume\r\n"
	}
	if err := os.WriteFile(fakeBin, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}
	stFake := (ClaudeAdapter{Binary: fakeBin}).Detect(context.Background())
	if !stFake.Matrix.CapabilitiesVerified || !stFake.Matrix.MockTested || stFake.Matrix.LiveTested {
		t.Fatalf("expected honest verification matrix (LiveTested must be false), got %+v", stFake.Matrix)
	}
}
