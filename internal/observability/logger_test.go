package observability

import (
	"context"
	"testing"

	"github.com/AVP-Dev/akes/internal/security"
)

func TestLogLevelFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want string
	}{
		{"", "info"},
		{"debug", "debug"},
		{"DEBUG", "debug"},
		{"warn", "warn"},
		{"warning", "warn"},
		{"error", "error"},
		{"verbose", "info"},
	} {
		t.Setenv("AKES_LOG_LEVEL", tc.env)
		if got := logLevelName(); got != tc.want {
			t.Fatalf("AKES_LOG_LEVEL=%q: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestDebugDisabledByDefault(t *testing.T) {
	t.Setenv("AKES_LOG_LEVEL", "")
	logger, err := NewLogger("", 0, 0, security.NewRedactor())
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	if logger.base.Enabled(context.Background(), 0-4) {
		t.Fatalf("debug must be disabled at default info level")
	}
	t.Setenv("AKES_LOG_LEVEL", "debug")
	debugLogger, err := NewLogger("", 0, 0, security.NewRedactor())
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	if !debugLogger.base.Enabled(context.Background(), 0-4) {
		t.Fatalf("debug must be enabled with AKES_LOG_LEVEL=debug")
	}
}
