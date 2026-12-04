package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
)

func TestBindDirectIntentRequiresProvenanceAndTypedScope(t *testing.T) {
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "u1"})
	ctx = domain.WithConversationID(ctx, "c1")
	ctx = domain.WithExecutionScopeID(ctx, "scope1")
	ctx = WithDirectUserIntent(ctx, true)
	ctx = WithTurnRequest(ctx, "Create the requested resource")
	binding, err := BindDirectIntent(ctx, "filesystem.create", []string{"/tmp/requested"})
	if err != nil {
		t.Fatal(err)
	}
	if binding.AuthorizationSource != "direct_user_request" || binding.UserID != "u1" || binding.ConversationID != "c1" || binding.ExecutionScopeID != "scope1" || binding.Operation != "filesystem.create" || len(binding.RequestSHA256) != 64 || !strings.Contains(binding.AuditMarker(), "request_sha256=") {
		t.Fatalf("incomplete direct intent binding: %+v marker=%q", binding, binding.AuditMarker())
	}
	unattended := WithDirectUserIntent(context.Background(), false)
	unattended = WithTurnRequest(unattended, "Create it")
	unattended = domain.WithUser(unattended, &domain.User{ID: "u1"})
	for name, tc := range map[string]struct {
		ctx       context.Context
		action    string
		resources []string
	}{
		"unattended turn":              {unattended, "filesystem.create", []string{"/tmp/item"}},
		"missing user":                 {WithTurnRequest(context.Background(), "Create it"), "filesystem.create", []string{"/tmp/item"}},
		"missing attended-turn marker": {WithTurnRequest(domain.WithUser(context.Background(), &domain.User{ID: "u1"}), "Create it"), "filesystem.create", []string{"/tmp/item"}},
		"missing current turn":         {domain.WithUser(context.Background(), &domain.User{ID: "u1"}), "filesystem.create", []string{"/tmp/item"}},
		"missing action":               {ctx, "", []string{"/tmp/item"}},
		"missing resources":            {ctx, "filesystem.create", nil},
		"empty resource":               {ctx, "filesystem.create", []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := BindDirectIntent(tc.ctx, tc.action, tc.resources); err == nil {
				t.Fatal("incomplete provenance or scope produced an authorization binding")
			}
		})
	}
}
