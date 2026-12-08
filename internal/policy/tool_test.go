package policy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

// TestGrantPathToolReachableAtPrepare verifies policy.grant_path is exposed to the conversation
// loop (AccessRead + AccessPrepare), so one-shot grants are usable from chat.
func TestGrantPathToolReachableAtPrepare(t *testing.T) {
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *Service { return nil }); err != nil {
		t.Fatalf("register: %v", err)
	}
	prepare := reg.DefinitionsForAccess(domain.AccessRead, domain.AccessPrepare)
	found := false
	for _, d := range prepare {
		if d.Function.Name == "policy.grant_path" {
			found = true
		}
	}
	if !found {
		t.Fatalf("policy.grant_path is not reachable at READ+PREPARE")
	}
}

// TestGrantPathRequiresPathNamedInTurn verifies an LLM cannot mint a grant for a path the user
// never named in the current turn (prompt-injection defense), while a named path is grantable.
func TestGrantPathRequiresPathNamedInTurn(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "akes.db")
	st, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO users(id, username, password_hash, role, created_at, updated_at) VALUES('u1','u1','hash','admin','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	ctx = domain.WithUser(ctx, &domain.User{ID: "u1", Username: "u1", Role: domain.RoleAdmin})
	svc := NewService(Config{Mode: ModeAutonomous}, NewStore(st.DB()))
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *Service { return svc }); err != nil {
		t.Fatalf("register: %v", err)
	}

	target := filepath.Join(t.TempDir(), "grantme")

	// Unnamed path in the turn: the model must NOT be able to grant it.
	unnamed := tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "сделай что-нибудь полезное"), true)
	body, _ := json.Marshal(map[string]any{"path": target, "impact": "destructive", "reason": "test"})
	res := reg.Execute(unnamed, "policy.grant_path", string(body))
	if res.OK {
		t.Fatalf("expected grant rejection for unnamed path, got success: %s", res.Output)
	}

	// Named path in the turn: grant succeeds.
	named := tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "разреши один раз "+target), true)
	res2 := reg.Execute(named, "policy.grant_path", string(body))
	if !res2.OK {
		t.Fatalf("expected grant success for named path, got error: %s", res2.Error)
	}
}
