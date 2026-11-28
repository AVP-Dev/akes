package memory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

func newTestMemoryStore(t *testing.T) (*Store, *storage.Store) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewStore(db, nil), db
}

func insertTestProject(t *testing.T, db *storage.Store, id, name string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := db.DB().Exec(`INSERT INTO projects(id, name, slug, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, id, name, id, now, now)
	if err != nil {
		t.Fatal(err)
	}
}

func TestBilingualSearchAndProjectIsolation(t *testing.T) {
	ms, db := newTestMemoryStore(t)
	ctx := context.Background()
	insertTestProject(t, db, "proj_a", "AuthService")
	insertTestProject(t, db, "proj_b", "BillingApp")

	_, err := ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeProject,
		ProjectID:    "proj_a",
		Category:     "architecture",
		CanonicalKey: "auth_middleware",
		Title:        "Авторизация в AuthService",
		Content:      "Проверка сессии через TokenValidator и JWT cookies",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeProject,
		ProjectID:    "proj_b",
		Category:     "architecture",
		CanonicalKey: "auth_middleware",
		Title:        "Авторизация в BillingApp",
		Content:      "Проверка сессии через TokenValidator",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Inflected Russian query ("авторизации") + English identifier ("TokenValidator") filtered to proj_a
	hits, err := ms.Search(ctx, SearchFilter{Query: "авторизации TokenValidator", ProjectID: "proj_a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ProjectID != "proj_a" {
		t.Fatalf("expected isolated proj_a hit, got %+v", hits)
	}
}

func TestDeduplicationSupersedingAndDeleteProtection(t *testing.T) {
	ms, db := newTestMemoryStore(t)
	ctx := context.Background()
	insertTestProject(t, db, "proj_1", "Core")

	// 1. Save initial decision
	d1, err := ms.Save(ctx, SaveInput{
		Scope:           domain.MemoryScopeDecision,
		ProjectID:       "proj_1",
		Category:        "database",
		CanonicalKey:    "db_engine",
		Title:           "Выбор БД",
		Content:         "Использовать PostgreSQL",
		Status:          domain.MemoryStatusActive,
		Source:          "user",
		SourceReference: "conv_1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Identical content hash deduplicates to same ID
	d1Dup, err := ms.Save(ctx, SaveInput{
		Scope:           domain.MemoryScopeDecision,
		ProjectID:       "proj_1",
		Category:        "database",
		CanonicalKey:    "db_engine_alt",
		Title:           "Выбор БД",
		Content:         "  Использовать PostgreSQL  ",
		Status:          domain.MemoryStatusActive,
		Source:          "user",
		SourceReference: "conv_2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if d1Dup.ID != d1.ID {
		t.Fatalf("expected dedup to reuse ID %s, got %s", d1.ID, d1Dup.ID)
	}

	// 3. Supersede decision with new choice
	d2, err := ms.Save(ctx, SaveInput{
		Scope:           domain.MemoryScopeDecision,
		ProjectID:       "proj_1",
		Category:        "database",
		CanonicalKey:    "db_engine",
		Title:           "Выбор БД",
		Content:         "Использовать SQLite WAL + FTS5",
		Status:          domain.MemoryStatusActive,
		Source:          "user",
		SourceReference: "conv_3",
		Supersede:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d2.SupersedesID != d1.ID {
		t.Fatalf("expected supersedes_id=%s, got %s", d1.ID, d2.SupersedesID)
	}
	oldLoaded, err := ms.Get(ctx, d1.ID)
	if err != nil || oldLoaded.Status != domain.MemoryStatusSuperseded {
		t.Fatalf("expected old entry to be superseded, got %+v err=%v", oldLoaded, err)
	}

	// Active search must NOT return superseded decision
	hits, err := ms.Search(ctx, SearchFilter{Query: "PostgreSQL", ProjectID: "proj_1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected superseded decision NOT to appear in active search, got %+v", hits)
	}

	// 4. Delete entry and verify automatic extraction cannot resurrect it
	if err := ms.Delete(ctx, d2.ID); err != nil {
		t.Fatal(err)
	}
	hitsAfterDel, err := ms.Search(ctx, SearchFilter{Query: "SQLite", ProjectID: "proj_1"})
	if err != nil || len(hitsAfterDel) != 0 {
		t.Fatalf("expected deleted entry not to be searchable, got %+v err=%v", hitsAfterDel, err)
	}

	_, err = ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeDecision,
		ProjectID:    "proj_1",
		CanonicalKey: "db_engine",
		Title:        "Выбор БД",
		Content:      "Использовать SQLite WAL + FTS5",
		Status:       domain.MemoryStatusCandidate,
		Source:       "agent",
	})
	if !errors.Is(err, ErrDeletedByUser) {
		t.Fatalf("expected ErrDeletedByUser when agent attempts to resurrect deleted entry, got %v", err)
	}
}
