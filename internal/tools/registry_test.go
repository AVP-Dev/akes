package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestRegistryValidationPermissionsTruncationTimeoutAndRedaction(t *testing.T) {
	reg := NewRegistry(32, nil, security.NewRedactor("top-secret-xyz"), nil)

	err := reg.Register(Tool{
		Name:        "my.read",
		Description: "read file",
		AccessLevel: domain.AccessRead,
		Timeout:     50 * time.Millisecond,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string"},
				"slow": map[string]any{"type": "boolean"},
			},
			"required": []string{"path"},
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			if slow, _ := args["slow"].(bool); slow {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(200 * time.Millisecond):
				}
			}
			return "secret=top-secret-xyz " + strings.Repeat("A", 100), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = reg.Register(Tool{
		Name:        "git.push",
		Description: "push",
		AccessLevel: domain.AccessPublish,
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return "pushed", nil
		},
	})

	// Missing required param -> failed validation
	res := reg.Execute(domain.WithUser(context.Background(), &domain.User{ID: "a", Role: domain.RoleAdmin}), "my.read", `{}`)
	if res.OK || !strings.Contains(res.Error, "missing required field") {
		t.Fatalf("expected missing required error, got %+v", res)
	}

	// Unexpected param -> rejected
	res = reg.Execute(domain.WithUser(context.Background(), &domain.User{ID: "a", Role: domain.RoleAdmin}), "my.read", `{"path":"a.go","extra":1}`)
	if res.OK || !strings.Contains(res.Error, "unexpected parameter") {
		t.Fatalf("expected unexpected parameter error, got %+v", res)
	}

	// Valid READ call -> redacted & truncated
	res = reg.Execute(domain.WithUser(context.Background(), &domain.User{ID: "a", Role: domain.RoleAdmin}), "my.read", `{"path":"a.go"}`)
	if !res.OK || !res.Truncated || strings.Contains(res.Output, "top-secret-xyz") {
		t.Fatalf("expected truncated redacted output, got %+v", res)
	}

	// Timeout enforcement
	res = reg.Execute(domain.WithUser(context.Background(), &domain.User{ID: "a", Role: domain.RoleAdmin}), "my.read", `{"path":"a.go","slow":true}`)
	if res.OK || !strings.Contains(res.Error, "deadline exceeded") {
		t.Fatalf("expected timeout error, got %+v", res)
	}

	// Permission denial for PUBLISH tool
	res = reg.Execute(context.Background(), "git.push", `{}`)
	if res.OK || !strings.Contains(res.Error, "denied") {
		t.Fatalf("expected permission denial for PUBLISH tool, got %+v", res)
	}
}
