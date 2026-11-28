package agents

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/storage"
)

func TestGenericAdapterAndDetection(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr := NewManager(store, map[string]string{
		"mock-sh": "sh -c echo\\ ok",
	})
	// Register a real POSIX binary generic adapter (`echo` or `sh`) for deterministic test
	mgr.Register(GenericAdapter{
		AgentName: "test-echo",
		Title:     "Test Echo Agent",
		Binary:    "echo",
		ArgTmpl:   []string{"{{workspace}}", "{{prompt}}"},
	})

	st, err := mgr.CheckOne(context.Background(), "test-echo")
	if err != nil || !st.Available {
		t.Fatalf("expected test-echo to be available, got %+v err=%v", st, err)
	}

	ad, _ := mgr.Get("test-echo")
	spec, err := ad.BuildCommand(LaunchRequest{
		WorkspaceDir: "/tmp/ws",
		Prompt:       "fix bug; rm -rf /",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Prompt is passed as discrete slice element, never concatenated into shell!
	if spec.Args[1] != "fix bug; rm -rf /" {
		t.Fatalf("unexpected discrete arg handling: %+v", spec.Args)
	}

	// Verify built-in adapters don't panic during DetectAll
	statuses := mgr.DetectAll(context.Background())
	if len(statuses) < 6 {
		t.Fatalf("expected at least 6 adapters, got %d", len(statuses))
	}
	for _, s := range statuses {
		if s.Name == "codex" && s.Available && !strings.Contains(s.CommandPath, "codex") {
			t.Fatalf("unexpected codex path %q", s.CommandPath)
		}
	}
}
