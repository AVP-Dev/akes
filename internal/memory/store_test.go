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

func TestArchiveAllActiveIsScopedAndReversible(t *testing.T) {
	ms, _ := newTestMemoryStore(t)
	owner := domain.WithUser(context.Background(), &domain.User{ID: "owner", Role: domain.RoleUser})
	other := domain.WithUser(context.Background(), &domain.User{ID: "other", Role: domain.RoleUser})
	for _, input := range []SaveInput{
		{Scope: domain.MemoryScopeUser, Title: "active", Content: "keep me", Status: domain.MemoryStatusActive, Source: "user"},
		{Scope: domain.MemoryScopeUser, Title: "candidate", Content: "candidate fact", Status: domain.MemoryStatusCandidate, Source: "agent"},
	} {
		if _, err := ms.Save(owner, input); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ms.Save(other, SaveInput{Scope: domain.MemoryScopeUser, Title: "other", Content: "other user's fact", Status: domain.MemoryStatusActive, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	count, err := ms.ArchiveAllActive(owner)
	if err != nil || count != 2 {
		t.Fatalf("expected two entries archived, count=%d err=%v", count, err)
	}
	archived, err := ms.Search(owner, SearchFilter{IncludeInactive: true, Status: domain.MemoryStatusArchived})
	if err != nil || len(archived) != 2 {
		t.Fatalf("archived entries should remain recoverable, got %+v err=%v", archived, err)
	}
	stillActive, err := ms.Search(other, SearchFilter{Status: domain.MemoryStatusActive})
	if err != nil || len(stillActive) != 1 || stillActive[0].Title != "other" {
		t.Fatalf("another user's memory must remain active, got %+v err=%v", stillActive, err)
	}
	if _, err := ms.ArchiveAllActive(context.Background()); err == nil {
		t.Fatal("unauthenticated bulk archive must fail")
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

func TestRetrieveRelevantProjectIsolationAndUpdateFTS(t *testing.T) {
	ms, db := newTestMemoryStore(t)
	ctx := context.Background()
	insertTestProject(t, db, "proj_x", "ProjectX")
	insertTestProject(t, db, "proj_y", "ProjectY")

	_, err := ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeUser,
		CanonicalKey: "pref_lang",
		Title:        "Язык ответов",
		Content:      "Отвечать кратко на русском и проверять auth",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	eX, err := ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeProject,
		ProjectID:    "proj_x",
		CanonicalKey: "secret_rule",
		Title:        "Правило ProjectX",
		Content:      "Использовать TokenValidator в auth",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ms.Save(ctx, SaveInput{
		Scope:        domain.MemoryScopeProject,
		ProjectID:    "proj_y",
		CanonicalKey: "secret_rule",
		Title:        "Секрет ProjectY",
		Content:      "Другой auth сервис только для ProjectY",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatal(err)
	}

	// RetrieveRelevant for proj_x must include proj_x and global user memory, never proj_y!
	snippets, err := ms.RetrieveRelevant(ctx, "proj_x", "auth", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(snippets) != 2 {
		t.Fatalf("expected 2 snippets (proj_x + global), got %+v", snippets)
	}
	for _, sn := range snippets {
		if sn.Title == "Секрет ProjectY" {
			t.Fatalf("proj_y memory leaked into proj_x RetrieveRelevant: %+v", sn)
		}
	}

	// Update eX content and verify FTS5 reflects new term and drops old term.
	if _, err := ms.Update(ctx, eX.ID, "", "Использовать SessionGuard вместо старого", "", ""); err != nil {
		t.Fatal(err)
	}
	oldHits, err := ms.Search(ctx, SearchFilter{Query: "TokenValidator", ProjectID: "proj_x"})
	if err != nil || len(oldHits) != 0 {
		t.Fatalf("expected old FTS term to disappear after update, got %+v err=%v", oldHits, err)
	}
	newHits, err := ms.Search(ctx, SearchFilter{Query: "SessionGuard", ProjectID: "proj_x"})
	if err != nil || len(newHits) != 1 {
		t.Fatalf("expected new FTS term after update, got %+v err=%v", newHits, err)
	}
}
