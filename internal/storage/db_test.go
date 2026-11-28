package storage

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestOpenMigrateIntegrityAndFTS5(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "akes.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	if err := store.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("integrity check: %v", err)
	}

	// Verify WAL mode is active
	var journalMode string
	if err := store.DB().QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected wal journal_mode, got %q", journalMode)
	}

	// Verify idempotent re-migration
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-migrate failed: %v", err)
	}

	// Insert bilingual memory entry and verify FTS5 unicode61 + trigram search
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.DB().Exec(`
		INSERT INTO memory_entries(id, scope, project_id, category, canonical_key, title, content, content_hash, status, source, source_reference, created_at, updated_at, last_accessed_at)
		VALUES ('mem_1', 'project', NULL, 'architecture', 'auth_flow_jwt', 'Авторизация пользователей', 'Реализована авторизация через JWT токены и обновление сессии AuthMiddleware', 'hash1', 'active', 'user', 'chat_1', ?, ?, ?)
	`, now, now, now)
	if err != nil {
		t.Fatalf("insert memory_entry: %v", err)
	}

	var matchedID string
	err = store.DB().QueryRow(`SELECT memory_id FROM memory_fts WHERE memory_fts MATCH 'JWT'`).Scan(&matchedID)
	if err != nil || matchedID != "mem_1" {
		t.Fatalf("unicode61 FTS5 failed: err=%v id=%q", err, matchedID)
	}

	// Russian morphology stem via trigram ("авторизации" matches "авторизация")
	var trigramID string
	err = store.DB().QueryRow(`SELECT memory_id FROM memory_trigram_fts WHERE memory_trigram_fts MATCH '"авторизаци"'`).Scan(&trigramID)
	if err != nil || trigramID != "mem_1" {
		t.Fatalf("trigram FTS5 failed for Russian stem: err=%v id=%q", err, trigramID)
	}

	// Verify message FTS5 triggers also work
	_, err = store.DB().Exec(`INSERT INTO conversations(id, title, language, created_at, updated_at) VALUES ('conv_1', 'Test', 'ru', ?, ?)`, now, now)
	if err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	_, err = store.DB().Exec(`INSERT INTO messages(id, conversation_id, role, content, created_at) VALUES ('msg_1', 'conv_1', 'user', 'Ошибка авторизации в модуле OAuth2', ?)`, now)
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}
	var msgMatch string
	if err := store.DB().QueryRow(`SELECT message_id FROM messages_fts WHERE messages_fts MATCH 'OAuth2'`).Scan(&msgMatch); err != nil || msgMatch != "msg_1" {
		t.Fatalf("messages_fts failed: err=%v id=%q", err, msgMatch)
	}
}

func TestConcurrentWritesAndBackupRestore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "akes.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			store.RecordAudit(context.Background(), "test", "concurrent_write", "tester", "item", string(rune('a'+idx)), "ok", map[string]int{"i": idx})
		}(i)
	}
	wg.Wait()
	close(errs)

	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM audit_events`).Scan(&count); err != nil {
		t.Fatalf("count audit_events: %v", err)
	}
	if count != 20 {
		t.Fatalf("expected 20 audit events, got %d", count)
	}

	backupFile := filepath.Join(dir, "backup.db")
	if err := store.BackupSnapshot(context.Background(), backupFile); err != nil {
		t.Fatalf("backup snapshot: %v", err)
	}

	restored, err := Open(backupFile)
	if err != nil {
		t.Fatalf("open restored backup: %v", err)
	}
	defer restored.Close()

	var restoredCount int
	if err := restored.DB().QueryRow(`SELECT COUNT(*) FROM audit_events`).Scan(&restoredCount); err != nil {
		t.Fatalf("count restored audit_events: %v", err)
	}
	if restoredCount != 20 {
		t.Fatalf("expected 20 audit events in backup, got %d", restoredCount)
	}
}
