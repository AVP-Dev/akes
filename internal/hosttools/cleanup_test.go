package hosttools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestHostDiskUsageAndCleanupPlan(t *testing.T) {
	root := t.TempDir()
	nm := filepath.Join(root, "node_modules")
	if err := os.MkdirAll(nm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nm, "bundle.js"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterTools(reg, "", func() []string { return []string{root} }, func() *policy.Service {
		return policy.NewService(policy.Config{Mode: policy.ModeAutonomous, TrustedRoots: []string{root}}, nil)
	}, nil); err != nil {
		t.Fatal(err)
	}

	ctx := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleAdmin})
	res := reg.Execute(ctx, "host.disk_usage", `{"path":"`+filepath.ToSlash(root)+`"}`)
	if !res.OK {
		t.Fatalf("host.disk_usage failed: %s", res.Error)
	}
	if strings.Contains(res.Output, ".env") {
		t.Fatalf("sensitive .env leaked in host.disk_usage output: %s", res.Output)
	}
	if !strings.Contains(res.Output, "safe_to_rebuild_or_clean") {
		t.Fatalf("expected safety classification for node_modules: %s", res.Output)
	}

	planArgs, _ := json.Marshal(map[string]any{
		"actions": []map[string]any{
			{"path": nm, "operation": "delete", "reason": "stale build deps"},
		},
	})
	planRes := reg.Execute(ctx, "host.cleanup_plan", string(planArgs))
	if !planRes.OK {
		t.Fatalf("host.cleanup_plan failed: %s", planRes.Error)
	}
	if !strings.Contains(planRes.Output, "awaiting_user_approval") {
		t.Fatalf("expected awaiting_user_approval in cleanup plan: %s", planRes.Output)
	}

	// Refuses paths outside allowed_project_roots.
	badPlan, _ := json.Marshal(map[string]any{
		"actions": []map[string]any{
			{"path": "/etc/passwd", "operation": "delete", "reason": "bad"},
		},
	})
	if badRes := reg.Execute(ctx, "host.cleanup_plan", string(badPlan)); badRes.OK {
		t.Fatalf("expected outside root cleanup plan to fail")
	}
}
