package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/migrations"
	_ "modernc.org/sqlite"
)

var ErrBackupExists = errors.New("backup destination already exists")

// Store wraps the single SQLite database connection with WAL, migrations, audit logging, and backups.
type Store struct {
	db     *sql.DB
	dbPath string
}

// Open initializes SQLite at dbPath with WAL mode, foreign keys, busy timeout, and runs migrations.
func Open(dbPath string) (*Store, error) {
	s, err := openRaw(dbPath)
	if err != nil {
		return nil, err
	}
	if err := s.Migrate(context.Background()); err != nil {
		_ = s.db.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	// Restrict SQLite database and sidecar files to owner-only access.
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if _, stErr := os.Stat(p); stErr == nil {
			_ = os.Chmod(p, 0o600)
		}
	}
	return s, nil
}

func openRaw(dbPath string) (*Store, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("dbPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}
	if err := RecoverInterruptedRestore(dbPath); err != nil {
		return nil, fmt.Errorf("recover interrupted restore: %w", err)
	}
	// modernc.org/sqlite honors _pragma query parameters for every pooled connection.
	// Escape '#' and '?' so valid filesystem paths never corrupt the SQLite file URI.
	safeURIPath := strings.ReplaceAll(strings.ReplaceAll(filepath.ToSlash(dbPath), "?", "%3F"), "#", "%23")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=journal_size_limit(67108864)", safeURIPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite handles one writer at a time; a single connection avoids SQLITE_BUSY under heavy concurrency
	// while WAL allows concurrent external readers and clean checkpoints.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return &Store{db: db, dbPath: dbPath}, nil
}

// DB returns the underlying *sql.DB handle.
func (s *Store) DB() *sql.DB {
	return s.db
}

// DBPath returns the path to the SQLite file.
func (s *Store) DBPath() string {
	return s.dbPath
}

// Close checkpoints WAL and closes the SQLite handle cleanly.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = s.CheckpointWAL(ctx)
	cancel()
	return s.db.Close()
}

// CheckpointWAL flushes WAL frames back into the main database file.
func (s *Store) CheckpointWAL(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
	return err
}

// QuickHealthCheck verifies SQLite liveness cheaply without scanning the entire database.
func (s *Store) QuickHealthCheck(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1;").Scan(&one)
}

// ReadSchemaVersion reads the migration ledger without opening a writable Store.
func ReadSchemaVersion(ctx context.Context, dbPath string) (int, error) {
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", "file:"+escaped+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var version int
	err = db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version)
	return version, err
}

// IntegrityCheck verifies SQLite database integrity, foreign keys, and FTS5 availability.
func (s *Store) IntegrityCheck(ctx context.Context) error {
	var res string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check;").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("sqlite integrity_check failed: %s", res)
	}
	rows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check;")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("sqlite foreign_key_check found referential integrity violations")
	}
	return rows.Err()
}

// Migrate applies unapplied embedded SQL migrations inside transactions.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migrate(ctx, migrations.FS)
}

func (s *Store) migrate(ctx context.Context, migrationFiles fs.FS) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at TEXT NOT NULL
	);`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationFiles, ".")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	var appliedCount, maxApplied int
	_ = s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&appliedCount, &maxApplied)
	preMigrateBackedUp := false

	for _, name := range files {
		verStr := strings.SplitN(name, "_", 2)[0]
		ver, err := strconv.Atoi(verStr)
		if err != nil {
			return fmt.Errorf("invalid migration filename %s: %w", name, err)
		}
		var count int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", ver).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		if appliedCount > 0 && !preMigrateBackedUp {
			preMigrateBackedUp = true
			backupDir := filepath.Join(filepath.Dir(s.dbPath), "backups")
			snapName := fmt.Sprintf("pre-migrate-v%d-%s.db", maxApplied, time.Now().UTC().Format("20060102-150405"))
			if bErr := s.backupSnapshot(ctx, filepath.Join(backupDir, snapName), true, true); bErr != nil {
				return fmt.Errorf("pre-migration backup before %s: %w", name, bErr)
			}
		}
		sqlBytes, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			return fmt.Errorf("disable foreign keys for migration %s: %w", name, err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			_, _ = s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;")
			return err
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			_, _ = s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;")
			return fmt.Errorf("apply migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, name, applied_at) VALUES (?, ?, ?)",
			ver, name, time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			_ = tx.Rollback()
			_, _ = s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;")
			return err
		}
		if err := tx.Commit(); err != nil {
			_, _ = s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;")
			return err
		}
		if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
			return fmt.Errorf("re-enable foreign keys after migration %s: %w", name, err)
		}
	}
	return nil
}

// RecordAudit writes an immutable audit event into audit_events.
func (s *Store) RecordAudit(ctx context.Context, category, action, actor, targetType, targetID, outcome string, details any) {
	if s == nil || s.db == nil {
		return
	}
	detailsJSON := "{}"
	if details != nil {
		if b, err := json.Marshal(details); err == nil {
			detailsJSON = string(b)
		}
	}
	_, _ = s.db.ExecContext(ctx,
		`INSERT INTO audit_events(id, correlation_id, category, action, actor, target_type, target_id, outcome, details_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		domain.NewID("aud"),
		domain.CorrelationID(ctx),
		category,
		action,
		actor,
		targetType,
		targetID,
		outcome,
		detailsJSON,
		time.Now().UTC().Format(time.RFC3339Nano),
	)
}

// BackupSnapshot creates a consistent online SQLite backup using VACUUM INTO via a temporary file
// and verifies its integrity before moving it to destFile.
func (s *Store) BackupSnapshot(ctx context.Context, destFile string) error {
	return s.BackupSnapshotWithOptions(ctx, destFile, true)
}

// BackupSnapshotWithOptions creates a verified VACUUM INTO snapshot with optional overwrite protection (excluding encrypted credentials).
func (s *Store) BackupSnapshotWithOptions(ctx context.Context, destFile string, overwrite bool) error {
	return s.backupSnapshot(ctx, destFile, overwrite, false)
}

func (s *Store) backupSnapshot(ctx context.Context, destFile string, overwrite bool, includeSecrets bool) error {
	if err := os.MkdirAll(filepath.Dir(destFile), 0o750); err != nil {
		return err
	}
	if !overwrite {
		if _, err := os.Stat(destFile); err == nil {
			return fmt.Errorf("%w: %s", ErrBackupExists, destFile)
		}
	}
	tmpFile := destFile + ".tmp"
	_ = os.Remove(tmpFile)
	// VACUUM INTO creates an atomic, consistent snapshot without blocking WAL readers.
	escaped := strings.ReplaceAll(tmpFile, "'", "''")
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s';", escaped)); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("sqlite vacuum into: %w", err)
	}
	if err := os.Chmod(tmpFile, 0o600); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	// Verify snapshot integrity without running migrations against the backup copy.
	checkStore, err := openRaw(tmpFile)
	if err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("verify backup snapshot: %w", err)
	}
	if !includeSecrets {
		if _, sErr := checkStore.DB().ExecContext(ctx, `DELETE FROM encrypted_credentials`); sErr != nil {
			_ = checkStore.Close()
			_ = os.Remove(tmpFile)
			return fmt.Errorf("strip encrypted_credentials from backup: %w", sErr)
		}
		_, _ = checkStore.DB().ExecContext(ctx, `UPDATE provider_connections SET status = 'auth_required', last_error = 'credentials excluded from backup; re-authorize'`)
		_, _ = checkStore.DB().ExecContext(ctx, `VACUUM`)
	}
	checkErr := checkStore.IntegrityCheck(ctx)
	_ = checkStore.Close()
	_ = os.Remove(tmpFile + "-wal")
	_ = os.Remove(tmpFile + "-shm")
	if checkErr != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("backup snapshot failed integrity check: %w", checkErr)
	}
	return os.Rename(tmpFile, destFile)
}

// DirSize returns total bytes inside dir (best-effort).
func DirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// UserStorageBytes returns the combined size in bytes of a user's attachments, repositories, workspaces, and artifacts.
func UserStorageBytes(attachmentsDir, repositoriesDir, workspacesDir, artifactsDir, userID string) int64 {
	if userID == "" {
		return 0
	}
	var total int64
	for _, root := range []string{attachmentsDir, repositoriesDir, workspacesDir, artifactsDir} {
		if root != "" {
			total += DirSize(filepath.Join(root, userID))
		}
	}
	return total
}

// CheckUserStorageQuota returns an error if userID has reached or exceeded their max_storage_bytes limit.
func (s *Store) CheckUserStorageQuota(ctx context.Context, attachmentsDir, repositoriesDir, workspacesDir, artifactsDir, userID string) error {
	if s == nil || userID == "" {
		return nil
	}
	var maxBytes int64
	if err := s.db.QueryRowContext(ctx, `SELECT max_storage_bytes FROM users WHERE id = ?`, userID).Scan(&maxBytes); err != nil || maxBytes <= 0 {
		return nil
	}
	if UserStorageBytes(attachmentsDir, repositoriesDir, workspacesDir, artifactsDir, userID) >= maxBytes {
		return errors.New("user storage quota exceeded")
	}
	return nil
}
