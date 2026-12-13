package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

func adminCtx() context.Context {
	return domain.WithUser(context.Background(), &domain.User{ID: "admin1", Role: domain.RoleAdmin})
}

func userCtx() context.Context {
	return domain.WithUser(context.Background(), &domain.User{ID: "user1", Role: domain.RoleUser})
}

func TestHostToolsRequireAdmin(t *testing.T) {
	reg := NewRegistry(4096, HostToolAdminGate{Next: DefaultPolicy{}}, nil, nil)
	for _, name := range []string{"fs.list", "fs.mkdir", "host.info", "host.browse", "terminal_exec", "terminal_request", "terminal_status", "file.create"} {
		if err := reg.Register(Tool{
			Name:        name,
			Description: name,
			AccessLevel: domain.AccessRead,
			Timeout:     time.Second,
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			Handler:     func(context.Context, map[string]any) (any, error) { return "ok", nil },
		}); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	for _, name := range []string{"fs.list", "fs.mkdir", "host.info", "terminal_exec", "file.create"} {
		if res := reg.Execute(userCtx(), name, `{}`); res.OK {
			t.Fatalf("non-admin must be denied for %s", name)
		}
		if res := reg.Execute(context.Background(), name, `{}`); res.OK {
			t.Fatalf("anonymous must be denied for %s", name)
		}
		if res := reg.Execute(adminCtx(), name, `{}`); !res.OK {
			t.Fatalf("admin must be allowed for %s: %s", name, res.Error)
		}
	}
	// Non-host tools remain available to regular users.
	if err := reg.Register(Tool{
		Name:        "project.fs_list",
		Description: "project list",
		AccessLevel: domain.AccessRead,
		Timeout:     time.Second,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler:     func(context.Context, map[string]any) (any, error) { return "ok", nil },
	}); err != nil {
		t.Fatal(err)
	}
	if res := reg.Execute(userCtx(), "project.fs_list", `{}`); !res.OK {
		t.Fatalf("project.fs_list must not be admin-gated: %s", res.Error)
	}
}

func TestRegisterDuplicatePanicsAndDynamicRejects(t *testing.T) {
	reg := NewRegistry(4096, HostToolAdminGate{Next: DefaultPolicy{}}, nil, nil)
	mk := func(name string) Tool {
		return Tool{
			Name:        name,
			Description: name,
			AccessLevel: domain.AccessRead,
			Timeout:     time.Second,
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
			Handler:     func(context.Context, map[string]any) (any, error) { return "ok", nil },
		}
	}
	if err := reg.Register(mk("dup.tool")); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("duplicate Register must panic")
			}
			if !strings.Contains(fmt.Sprintf("%v", r), "duplicate") {
				t.Fatalf("panic must mention duplicate, got %v", r)
			}
		}()
		_ = reg.Register(mk("dup.tool"))
	}()
	if err := reg.RegisterDynamic(mk("dup.tool")); err == nil {
		t.Fatal("duplicate RegisterDynamic must return an error")
	}
	if err := reg.RegisterDynamic(mk("fresh.tool")); err != nil {
		t.Fatalf("fresh dynamic registration must succeed: %v", err)
	}
}
