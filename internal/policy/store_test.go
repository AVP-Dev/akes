package policy

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func policyTestContextWithUser(ctx context.Context, userID string) context.Context {
	return domain.WithUser(ctx, &domain.User{ID: userID, Username: userID, Role: domain.RoleAdmin})
}

func TestStoreMatchAndConsumeOneShot(t *testing.T) {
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
	ctx = policyTestContextWithUser(ctx, "u1")
	store := NewStore(st.DB())

	canonical := filepath.Join(evalPath(t, t.TempDir()), "repo")
	grant, err := store.CreateGrant(ctx, Grant{
		Impact:        ImpactAdditive,
		Operation:     "mkdir",
		Path:          canonical,
		CanonicalPath: canonical,
		Reason:        "test",
		MaxUses:       1,
		ExpiresAt:     time.Now().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateGrant: %v", err)
	}
	if grant.Status != "active" {
		t.Fatalf("expected active grant, got %+v", grant)
	}

	matched, err := store.MatchAndConsume(ctx, Request{Impact: ImpactAdditive, Operation: "mkdir"}, canonical)
	if err != nil {
		t.Fatalf("MatchAndConsume: %v", err)
	}
	if matched == nil || matched.ID != grant.ID {
		t.Fatalf("expected grant match, got %+v", matched)
	}

	matched2, err := store.MatchAndConsume(ctx, Request{Impact: ImpactAdditive, Operation: "mkdir"}, canonical)
	if err != nil {
		t.Fatalf("MatchAndConsume second: %v", err)
	}
	if matched2 != nil {
		t.Fatalf("expected one-shot grant to be consumed, got %+v", matched2)
	}
}
