package storage

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/AVP-Dev/akes/migrations"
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

func TestTaskCompletionRevokesScopedTerminalGrant(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "grant-trigger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.DB().Exec(`INSERT INTO tasks(id,title,description,spec_hash,status,created_at,updated_at) VALUES('task-grant','scoped grant test','test','hash','running',?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().Exec(`INSERT INTO terminal_permission_grants(id,user_id,task_id,grant_mode,command,created_at,expires_at) VALUES('grant-task','user-task','task-grant','task','touch',?,?)`, now, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB().Exec(`UPDATE tasks SET status='completed' WHERE id='task-grant'`); err != nil {
		t.Fatal(err)
	}
	var revoked string
	if err := store.DB().QueryRow(`SELECT revoked_at FROM terminal_permission_grants WHERE id='grant-task'`).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked == "" {
		t.Fatal("task grant was not revoked when its task completed")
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

func TestScale1000MessagesFTSAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "scale.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`INSERT INTO conversations(id, title, language, created_at, updated_at) VALUES ('conv_scale', 'Scale', 'ru', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}

	tx, err := store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO messages(id, conversation_id, role, content, created_at) VALUES (?, 'conv_scale', 'user', ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		id := "msg_" + string(rune('0'+(i/1000)%10)) + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		content := "Сообщение о тестировании авторизации и целостности базы данных SQLite WAL FTS5 номер " + id
		if _, err := stmt.Exec(id, content, now); err != nil {
			t.Fatal(err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Delete 100 messages and verify FTS triggers + integrity_check + foreign_key_check remain clean
	if _, err := store.DB().Exec(`DELETE FROM messages WHERE id LIKE 'msg_00%'`); err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'авторизации'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 900 {
		t.Fatalf("expected 900 FTS hits after deleting 100 messages, got %d", cnt)
	}
	if err := store.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("integrity check after scale delete failed: %v", err)
	}
}

func TestPreMigrationBackupCreatedOnUpgrade(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "akes.db")
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil || len(files) < 2 {
		t.Fatalf("expected at least two migrations, got %v (%v)", files, err)
	}
	previous := fstest.MapFS{}
	for _, file := range files[:len(files)-1] {
		data, err := migrations.FS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		previous[file] = &fstest.MapFile{Data: data}
	}
	store, err := openRaw(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.migrate(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	var backupVersion int
	if err := store.DB().QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&backupVersion); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(dbPath)
	if err != nil {
		t.Fatalf("upgrade Open failed: %v", err)
	}
	defer upgraded.Close()
	var upgradedCount int
	if err := upgraded.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&upgradedCount); err != nil || upgradedCount != len(files) {
		t.Fatalf("expected all %d migrations after upgrade, got %d (%v)", len(files), upgradedCount, err)
	}

	matches, err := filepath.Glob(filepath.Join(dir, "backups", fmt.Sprintf("pre-migrate-v%d-*.db", backupVersion)))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 pre-migration backup snapshot, got matches=%v err=%v", matches, err)
	}
	snap, err := openRaw(matches[0])
	if err != nil {
		t.Fatalf("open pre-migration snapshot: %v", err)
	}
	defer snap.Close()
	if err := snap.IntegrityCheck(context.Background()); err != nil {
		t.Fatalf("pre-migration snapshot failed integrity check: %v", err)
	}
	var snapshotCount int
	if err := snap.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&snapshotCount); err != nil || snapshotCount != len(files)-1 {
		t.Fatalf("expected %d migrations in backup, got %d (%v)", len(files)-1, snapshotCount, err)
	}
}
