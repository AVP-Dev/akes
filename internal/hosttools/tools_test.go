package hosttools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestHostInfoAndBrowseRespectsAllowedRoots(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "Work")
	if err := os.MkdirAll(filepath.Join(workDir, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "readme.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry(65536, nil, nil, nil)
	if err := RegisterTools(reg, "", func() []string { return []string{workDir} }, func() *policy.Service {
		return policy.NewService(policy.Config{Mode: policy.ModeAutonomous, TrustedRoots: []string{workDir}}, nil)
	}, nil); err != nil {
		t.Fatalf("RegisterTools: %v", err)
	}

	ctx := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleAdmin})
	infoRes := reg.Execute(ctx, "host.info", `{}`)
	if !infoRes.OK {
		t.Fatalf("host.info failed: %+v", infoRes)
	}

	browseArgs, err := json.Marshal(map[string]string{"path": workDir})
	if err != nil {
		t.Fatal(err)
	}
	browseRes := reg.Execute(ctx, "host.browse", string(browseArgs))
	if !browseRes.OK {
		t.Fatalf("host.browse failed: %+v", browseRes)
	}
	if !containsStr(browseRes.Output, "alpha") || !containsStr(browseRes.Output, "readme.txt") {
		t.Fatalf("expected alpha and readme.txt in output: %s", browseRes.Output)
	}
	if containsStr(browseRes.Output, ".env") {
		t.Fatalf(".env must be hidden from host.browse: %s", browseRes.Output)
	}

	// Outside allowed roots must be denied.
	denyRes := reg.Execute(ctx, "host.browse", `{"path":"/etc"}`)
	if denyRes.OK {
		t.Fatalf("expected /etc outside allowed_project_roots to fail, got: %+v", denyRes)
	}
}

func containsStr(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && (func() bool {
		for i := 0; i <= len(haystack)-len(needle); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})())
}
