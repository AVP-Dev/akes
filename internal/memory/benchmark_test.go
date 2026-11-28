package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestMemoryEvaluationBenchmarkG5(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "akes-bench.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ms := NewStore(db, nil)
	ctx := context.Background()

	insertTestProject(t, db, "proj_alpha", "AlphaCore")
	insertTestProject(t, db, "proj_beta", "BetaPayments")

	// Seed rich RU/EN corpus covering decisions, architectures, errors, alternatives, remaining work, and provenance.
	seedEntries := []SaveInput{
		{
			Scope: domain.MemoryScopeDecision, ProjectID: "proj_alpha", Category: "architecture",
			CanonicalKey: "db_engine", Title: "ADR-001: Выбор SQLite FTS5",
			Content: "Выбрали pure-Go SQLite с WAL и FTS5 вместо внешней векторной БД ради единого бинарника.",
			Status:  domain.MemoryStatusActive, Source: "user", SourceReference: "conv_old_1",
		},
		{
			Scope: domain.MemoryScopeDecision, ProjectID: "proj_alpha", Category: "architecture",
			CanonicalKey: "auth_mode", Title: "ADR-002: Аутентификация сессий",
			Content: "Первоначально рассматривали JWT cookies, затем перешли на PBKDF2 + HMAC cookie sessions.",
			Status:  domain.MemoryStatusActive, Source: "user",
		},
		{
			Scope: domain.MemoryScopeDecision, ProjectID: "proj_alpha", Category: "architecture",
			CanonicalKey: "sandbox_choice", Title: "Политика изоляции",
			Content: "Временное решение: запуск без sandbox (устарело).",
			Status:  domain.MemoryStatusActive, Source: "user",
		},
		{
			Scope: domain.MemoryScopeExperience, ProjectID: "proj_alpha", Category: "troubleshooting",
			CanonicalKey: "bwrap_var_symlink", Title: "Ошибка sandbox-exec /var/folders",
			Content: "На macOS TempDir ссылается на /private/var/folders; требуется EvalSymlinks перед передачей пути в Seatbelt.",
			Status:  domain.MemoryStatusActive, Source: "verified_fact",
		},
		{
			Scope: domain.MemoryScopeProject, ProjectID: "proj_alpha", Category: "roadmap",
			CanonicalKey: "remaining_g4b", Title: "Оставшиеся задачи проекта",
			Content: "Потоковый ASR (G4b) и удалённые SSH-исполнители отложены до подтверждения на Linux.",
			Status:  domain.MemoryStatusActive, Source: "user",
		},
		{
			Scope: domain.MemoryScopeProject, ProjectID: "proj_beta", Category: "architecture",
			CanonicalKey: "beta_stripe", Title: "Billing gateway",
			Content: "BetaPayments использует idempotent webhook reconciliation и PostgreSQL.",
			Status:  domain.MemoryStatusActive, Source: "user",
		},
		// Unconfirmed model assumption with lower provenance priority
		{
			Scope: domain.MemoryScopeProject, ProjectID: "proj_alpha", Category: "assumption",
			CanonicalKey: "model_guess_db", Title: "Предположение о кэше",
			Content: "Модель предположила использование Redis для SQLite кэша.",
			Status:  domain.MemoryStatusActive, Source: "agent",
		},
	}
	for _, item := range seedEntries {
		if _, err := ms.Save(ctx, item); err != nil {
			t.Fatalf("seed Save %q failed: %v", item.CanonicalKey, err)
		}
	}

	// Supersede sandbox_choice so old decision MUST NOT appear in active searches
	if _, err := ms.Save(ctx, SaveInput{
		Scope: domain.MemoryScopeDecision, ProjectID: "proj_alpha", Category: "architecture",
		CanonicalKey: "sandbox_choice", Title: "Политика изоляции (обновлено)",
		Content: "Мы изменили предыдущее решение: обязательный fail-closed bwrap или sandbox-exec с RevisionID привязкой.",
		Status:  domain.MemoryStatusActive, Source: "user", Supersede: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Critic note MUST default to candidate (not active) and not pollute active decisions
	critEntry, err := ms.Save(ctx, SaveInput{
		Scope: domain.MemoryScopeExperience, ProjectID: "proj_alpha", Category: "critic",
		CanonicalKey: "critic_style_note", Title: "Замечание критика",
		Content: "Неблокирующее замечание: разбить длинный helper в SQLite.",
		Source:  "critic",
	})
	if err != nil {
		t.Fatal(err)
	}
	if critEntry.Status != domain.MemoryStatusCandidate {
		t.Fatalf("expected critic memory entry to default to candidate, got %s", critEntry.Status)
	}

	// Deleted secret/obsolete entry must stay unretrievable and cannot be auto-restored
	toDel, err := ms.Save(ctx, SaveInput{
		Scope: domain.MemoryScopeProject, ProjectID: "proj_alpha", Category: "temp",
		CanonicalKey: "deleted_rule", Title: "Удалённое правило",
		Content: "Секретный временный обход DeprecatedBypassToken",
		Status:  domain.MemoryStatusActive, Source: "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Delete(ctx, toDel.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.Save(ctx, SaveInput{
		Scope: domain.MemoryScopeProject, ProjectID: "proj_alpha", Category: "temp",
		CanonicalKey: "deleted_rule", Title: "Удалённое правило",
		Content: "Секретный временный обход DeprecatedBypassToken",
		Status:  domain.MemoryStatusActive, Source: "agent",
	}); !errors.Is(err, ErrDeletedByUser) {
		t.Fatalf("expected ErrDeletedByUser preventing auto-restore, got %v", err)
	}

	// Evaluation queries matching docs/growth-roadmap.md §8.2
	evalCases := []struct {
		name      string
		projectID string
		query     string
		wantKey   string
		forbidSub string
	}{
		{"why_architecture_sqlite", "proj_alpha", "Почему выбрали эту архитектуру базу данных SQLite?", "db_engine", "BetaPayments"},
		{"considered_alternatives", "proj_alpha", "Какие варианты аутентификации рассматривали?", "auth_mode", ""},
		{"changed_previous_decision", "proj_alpha", "Какое решение приняли по политике изоляции?", "sandbox_choice", "временное решение: запуск без sandbox"},
		{"past_errors_ru_en", "proj_alpha", "Какие ошибки уже встречались с Seatbelt или sandbox?", "bwrap_var_symlink", ""},
		{"remaining_work", "proj_alpha", "Что осталось сделать по проекту?", "remaining_g4b", ""},
		{"exact_english_id", "proj_alpha", "EvalSymlinks", "bwrap_var_symlink", ""},
		{"project_isolation", "proj_beta", "PostgreSQL billing webhook", "beta_stripe", "AlphaCore"},
	}

	start := time.Now()
	hits := 0
	for _, tc := range evalCases {
		res, sErr := ms.Search(ctx, SearchFilter{Query: tc.query, ProjectID: tc.projectID, Limit: 5})
		if sErr != nil {
			t.Fatalf("%s search error: %v", tc.name, sErr)
		}
		found := false
		for _, r := range res {
			if r.CanonicalKey == tc.wantKey {
				found = true
			}
			if tc.forbidSub != "" && strings.Contains(strings.ToLower(r.Content), strings.ToLower(tc.forbidSub)) {
				t.Fatalf("%s returned forbidden/stale/cross-project content: %+v", tc.name, r)
			}
			if strings.Contains(r.Content, "DeprecatedBypassToken") {
				t.Fatalf("%s returned deleted memory entry!", tc.name)
			}
		}
		if found {
			hits++
		} else {
			t.Errorf("%s missed expected canonical_key=%q; got=%+v", tc.name, tc.wantKey, res)
		}
	}
	elapsed := time.Since(start)
	hitRate := float64(hits) / float64(len(evalCases))
	if hitRate < 1.0 {
		t.Fatalf("expected 100%% curated benchmark hit rate, got %.2f (%d/%d)", hitRate, hits, len(evalCases))
	}

	// Verify active RetrieveRelevant attaches provenance source metadata cleanly
	snips, err := ms.RetrieveRelevant(ctx, "proj_alpha", "SQLite кэш архитектура", 5)
	if err != nil || len(snips) == 0 {
		t.Fatalf("RetrieveRelevant failed: %v", err)
	}
	// Confirmed "user" db_engine entry should rank ahead of "agent" assumption when both mention SQLite!
	if snips[0].Source != "user" {
		t.Fatalf("expected user-confirmed decision ranked first above agent assumption, got %+v", snips)
	}

	// Verify months-old original discussion FTS5 retrieval
	convSvc := conversation.NewService(db, nil, nil, nil, security.NewRedactor(), 5, 30)
	conv, err := convSvc.CreateConversation(ctx, "proj_alpha", "Старое обсуждение", "ru")
	if err != nil {
		t.Fatal(err)
	}
	oldTS := time.Now().UTC().Add(-120 * 24 * time.Hour).Format(time.RFC3339Nano)
	_, err = db.DB().ExecContext(ctx,
		`INSERT INTO messages(id, conversation_id, role, content, created_at) VALUES (?, ?, 'user', ?, ?)`,
		domain.NewID("msg"), conv.ID, "Четыре месяца назад обсуждали протокол RevisionSnapshot", oldTS,
	)
	if err != nil {
		t.Fatal(err)
	}
	msgHits, err := convSvc.SearchMessagesFTS(ctx, "протокол RevisionSnapshot", "proj_alpha", 5)
	if err != nil || len(msgHits) != 1 {
		t.Fatalf("expected months-old message FTS5 hit, got %+v err=%v", msgHits, err)
	}

	var dbSize int64
	if st, stErr := os.Stat(dbPath); stErr == nil {
		dbSize = st.Size()
	}
	t.Logf("G5 Benchmark: hit_rate=%.0f%% (%d/%d) latency=%s db_bytes=%d", hitRate*100, hits, len(evalCases), elapsed, dbSize)
	_ = fmt.Sprintf("bench=%d", dbSize)
}

func BenchmarkMemoryRetrievalG5(b *testing.B) {
	db, err := storage.Open(filepath.Join(b.TempDir(), "akes-bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	ms := NewStore(db, nil)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = db.DB().Exec(`INSERT INTO projects(id, name, slug, created_at, updated_at) VALUES ('p1', 'Core', 'core', ?, ?)`, now, now)
	for i := 0; i < 100; i++ {
		_, _ = ms.Save(ctx, SaveInput{
			Scope:        domain.MemoryScopeProject,
			ProjectID:    "p1",
			Category:     "notes",
			CanonicalKey: fmt.Sprintf("k_%d", i),
			Title:        fmt.Sprintf("Запись #%d про SQLite bwrap", i),
			Content:      fmt.Sprintf("Детали проверки FTS5 и производительности #%d", i),
			Status:       domain.MemoryStatusActive,
			Source:       "user",
		})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ms.Search(ctx, SearchFilter{Query: "производительность SQLite bwrap", ProjectID: "p1", Limit: 5})
	}
}
