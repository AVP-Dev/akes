package skills

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestSkillsStore_VersioningAndUserIsolation(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	skStore := NewStore(store)
	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Username: "u1", Role: domain.RoleUser})
	ctxU2 := domain.WithUser(context.Background(), &domain.User{ID: "u2", Username: "u2", Role: domain.RoleUser})

	sk1, err := skStore.Save(ctxU1, SaveInput{
		Name:        "deploy-checks",
		Description: "Run pre-deploy checks",
		Content:     "1. Run go test ./...",
		ChangeNote:  "initial",
	})
	if err != nil {
		t.Fatalf("save v1: %v", err)
	}
	if sk1.Version != 1 {
		t.Fatalf("expected version 1, got %d", sk1.Version)
	}

	sk2, err := skStore.Save(ctxU1, SaveInput{
		Name:        "deploy-checks",
		Description: "Run pre-deploy checks (updated)",
		Content:     "1. Run ./scripts/verify-project.sh",
		ChangeNote:  "use full gate",
	})
	if err != nil {
		t.Fatalf("save v2: %v", err)
	}
	if sk2.Version != 2 {
		t.Fatalf("expected version 2, got %d", sk2.Version)
	}

	revs, err := skStore.ListRevisions(ctxU1, sk2.ID)
	if err != nil || len(revs) != 2 {
		t.Fatalf("expected 2 revisions, got %d (err=%v)", len(revs), err)
	}

	// Cross-user isolation: u2 must not see u1's skill or archive it.
	u2List, err := skStore.List(ctxU2, "", 10)
	if err != nil {
		t.Fatalf("u2 list: %v", err)
	}
	if len(u2List) != 0 {
		t.Fatalf("expected 0 skills for u2, got %d", len(u2List))
	}
	if err := skStore.Archive(ctxU2, sk2.ID); err == nil {
		t.Fatal("expected u2 archive of u1 skill to fail")
	}
}
