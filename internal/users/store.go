package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrAlreadyInitialized = errors.New("system already initialized with an admin user")
	ErrUserNotFound       = errors.New("user not found")
	ErrUserExists         = errors.New("username already exists")
	ErrInvalidUsername    = errors.New("username must be 1-64 chars of [a-zA-Z0-9._-]")
	ErrLastAdmin          = errors.New("cannot block or demote the last active admin")
)

var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Store manages human user accounts, roles, status, and single-user migration.
type Store struct {
	store *storage.Store
}

// NewStore creates a Store backed by the main SQLite store.
func NewStore(s *storage.Store) *Store {
	return &Store{store: s}
}

// ValidateUsername checks whether username satisfies safe identifier constraints.
func ValidateUsername(username string) error {
	if !usernameRe.MatchString(strings.TrimSpace(username)) {
		return ErrInvalidUsername
	}
	return nil
}

// Count returns the total number of registered users.
func (s *Store) Count(ctx context.Context) (int, error) {
	var n int
	err := s.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// CreateFirstAdmin atomically creates the initial admin user if no users exist yet.
func (s *Store) CreateFirstAdmin(ctx context.Context, username, passwordHash, lang, theme string) (*domain.User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		username = "admin"
	}
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if strings.TrimSpace(passwordHash) == "" {
		return nil, errors.New("password hash is required")
	}
	lang, theme = normalizePrefs(lang, theme)

	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, ErrAlreadyInitialized
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	u := &domain.User{
		ID:        domain.NewID("usr"),
		Username:  username,
		Role:      domain.RoleAdmin,
		Status:    domain.UserStatusActive,
		Language:  lang,
		Theme:     theme,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		u.ID, u.Username, string(u.Role), string(u.Status), passwordHash, u.Language, u.Theme, u.CreatedAt, u.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return u, nil
}

// CreateUser creates a new user account (admin or user).
func (s *Store) CreateUser(ctx context.Context, username string, role domain.UserRole, passwordHash string, mustChange bool, lang, theme string) (*domain.User, error) {
	username = strings.TrimSpace(username)
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if role != domain.RoleAdmin && role != domain.RoleUser {
		return nil, fmt.Errorf("invalid role: %s", role)
	}
	if strings.TrimSpace(passwordHash) == "" {
		return nil, errors.New("password hash is required")
	}
	lang, theme = normalizePrefs(lang, theme)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mc := 0
	if mustChange {
		mc = 1
	}
	u := &domain.User{
		ID:                 domain.NewID("usr"),
		Username:           username,
		Role:               role,
		Status:             domain.UserStatusActive,
		MustChangePassword: mustChange,
		Language:           lang,
		Theme:              theme,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	_, err := s.store.DB().ExecContext(ctx,
		`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, string(u.Role), string(u.Status), passwordHash, mc, u.Language, u.Theme, u.CreatedAt, u.UpdatedAt,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrUserExists
		}
		return nil, err
	}
	return u, nil
}

// GetByID returns a user by ID without exposing password hash.
func (s *Store) GetByID(ctx context.Context, id string) (*domain.User, error) {
	return s.scanOne(ctx, `SELECT id, username, role, status, must_change_password, language, theme, max_concurrent_tasks, max_storage_bytes, last_login_at, created_at, updated_at FROM users WHERE id = ?`, id)
}

// GetByUsername returns a user by username without exposing password hash.
func (s *Store) GetByUsername(ctx context.Context, username string) (*domain.User, error) {
	return s.scanOne(ctx, `SELECT id, username, role, status, must_change_password, language, theme, max_concurrent_tasks, max_storage_bytes, last_login_at, created_at, updated_at FROM users WHERE username = ?`, strings.TrimSpace(username))
}

// GetAuthByUsername returns the user and their stored password hash for login verification.
func (s *Store) GetAuthByUsername(ctx context.Context, username string) (*domain.User, string, error) {
	var u domain.User
	var roleStr, statusStr, hash string
	var mustChange int
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT id, username, role, status, password_hash, must_change_password, language, theme, max_concurrent_tasks, max_storage_bytes, last_login_at, created_at, updated_at
		 FROM users WHERE username = ?`,
		strings.TrimSpace(username),
	).Scan(
		&u.ID, &u.Username, &roleStr, &statusStr, &hash, &mustChange,
		&u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes,
		&u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrUserNotFound
	}
	if err != nil {
		return nil, "", err
	}
	u.Role = domain.UserRole(roleStr)
	u.Status = domain.UserStatus(statusStr)
	u.MustChangePassword = mustChange != 0
	return &u, hash, nil
}

// GetAuthByID returns the user and their stored password hash for re-authentication (e.g. password change).
func (s *Store) GetAuthByID(ctx context.Context, id string) (*domain.User, string, error) {
	var u domain.User
	var roleStr, statusStr, hash string
	var mustChange int
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT id, username, role, status, password_hash, must_change_password, language, theme, max_concurrent_tasks, max_storage_bytes, last_login_at, created_at, updated_at
		 FROM users WHERE id = ?`,
		id,
	).Scan(
		&u.ID, &u.Username, &roleStr, &statusStr, &hash, &mustChange,
		&u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes,
		&u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrUserNotFound
	}
	if err != nil {
		return nil, "", err
	}
	u.Role = domain.UserRole(roleStr)
	u.Status = domain.UserStatus(statusStr)
	u.MustChangePassword = mustChange != 0
	return &u, hash, nil
}

// List returns all users (safe fields only, ordered by created_at ASC).
func (s *Store) List(ctx context.Context) ([]domain.User, error) {
	rows, err := s.store.DB().QueryContext(ctx,
		`SELECT id, username, role, status, must_change_password, language, theme, max_concurrent_tasks, max_storage_bytes, last_login_at, created_at, updated_at
		 FROM users ORDER BY created_at ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.User
	for rows.Next() {
		var u domain.User
		var roleStr, statusStr string
		var mustChange int
		if err := rows.Scan(
			&u.ID, &u.Username, &roleStr, &statusStr, &mustChange,
			&u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes,
			&u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
		u.Role = domain.UserRole(roleStr)
		u.Status = domain.UserStatus(statusStr)
		u.MustChangePassword = mustChange != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetStatus blocks or activates a user. Prevents blocking the last active admin and revokes sessions when blocking.
func (s *Store) SetStatus(ctx context.Context, targetID string, status domain.UserStatus) error {
	if status != domain.UserStatusActive && status != domain.UserStatusBlocked {
		return fmt.Errorf("invalid status: %s", status)
	}
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var roleStr string
	err = tx.QueryRowContext(ctx, `SELECT role FROM users WHERE id = ?`, targetID).Scan(&roleStr)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return err
	}

	if status == domain.UserStatusBlocked && domain.UserRole(roleStr) == domain.RoleAdmin {
		var otherActiveAdmins int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active' AND id != ?`,
			targetID,
		).Scan(&otherActiveAdmins); err != nil {
			return err
		}
		if otherActiveAdmins == 0 {
			return ErrLastAdmin
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if status == domain.UserStatusBlocked {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET status = ?, auth_version = auth_version + 1, updated_at = ? WHERE id = ?`, string(status), now, targetID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ?`, targetID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET status = ?, updated_at = ? WHERE id = ?`, string(status), now, targetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdatePassword updates a user's password hash, sets must_change_password, and revokes all existing sessions.
func (s *Store) UpdatePassword(ctx context.Context, targetID, newHash string, mustChange bool) error {
	if strings.TrimSpace(newHash) == "" {
		return errors.New("password hash is required")
	}
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	mc := 0
	if mustChange {
		mc = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = ?, auth_version = auth_version + 1, updated_at = ? WHERE id = ?`,
		newHash, mc, now, targetID,
	)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return ErrUserNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ?`, targetID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetAuthState returns the user's current status and auth_version from SQLite (for cross-process revocation detection).
func (s *Store) GetAuthState(ctx context.Context, userID string) (string, int, error) {
	var st string
	var ver int
	err := s.store.DB().QueryRowContext(ctx, `SELECT status, auth_version FROM users WHERE id = ?`, userID).Scan(&st, &ver)
	return st, ver, err
}

// UpdateLastLogin records the timestamp of the user's most recent successful login.
func (s *Store) UpdateLastLogin(ctx context.Context, userID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.store.DB().ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, now, userID)
	return err
}

// UpdatePreferences updates a user's language and theme preferences.
func (s *Store) UpdatePreferences(ctx context.Context, userID, lang, theme string) error {
	lang, theme = normalizePrefs(lang, theme)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.store.DB().ExecContext(ctx,
		`UPDATE users SET language = ?, theme = ?, updated_at = ? WHERE id = ?`,
		lang, theme, now, userID,
	)
	return err
}

// SetLimits updates per-user resource limits (max_concurrent_tasks, max_storage_bytes).
func (s *Store) SetLimits(ctx context.Context, targetID string, maxConcurrentTasks int, maxStorageBytes int64) error {
	if maxConcurrentTasks < 0 {
		maxConcurrentTasks = 0
	}
	if maxStorageBytes < 0 {
		maxStorageBytes = 0
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.store.DB().ExecContext(ctx,
		`UPDATE users SET max_concurrent_tasks = ?, max_storage_bytes = ?, updated_at = ? WHERE id = ?`,
		maxConcurrentTasks, maxStorageBytes, now, targetID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrUserNotFound
	}
	return nil
}

// MigrateSingleUser idempotently migrates an existing single-user AKES installation to multi-user.
// It creates the initial admin account from cfg.Auth (preserving its password hash), assigns all
// pre-existing user-owned rows to that admin, and revokes legacy un-scoped sessions.
// On a fresh installation (no users, no password hash, no existing data), it returns migrated=false.
func (s *Store) MigrateSingleUser(ctx context.Context, cfg *config.Config) (bool, string, error) {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()

	var userCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&userCount); err != nil {
		return false, "", err
	}

	var adminID string
	if userCount > 0 {
		// Check if any orphaned rows remain from an interrupted migration.
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE role = 'admin' ORDER BY created_at ASC LIMIT 1`).Scan(&adminID); err != nil {
			return false, "", nil
		}
		backfilled, err := backfillOwner(ctx, tx, adminID)
		if err != nil {
			return false, "", err
		}
		if !backfilled {
			return false, "", nil
		}
		if err := tx.Commit(); err != nil {
			return false, "", err
		}
		return true, adminID, nil
	}

	hasCfgAuth := cfg != nil && strings.TrimSpace(cfg.Auth.PasswordHash) != ""
	hasExistingData := false
	for _, tbl := range []string{"projects", "conversations", "memory_entries", "tasks", "attachments"} {
		var cnt int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&cnt); err == nil && cnt > 0 {
			hasExistingData = true
			break
		}
	}
	if !hasCfgAuth && !hasExistingData {
		return false, "", nil
	}

	username := "admin"
	lang := "ru"
	theme := "dark"
	passHash := "!locked-reset-required"
	mustChange := 1
	if cfg != nil {
		if u := strings.TrimSpace(cfg.Auth.Username); u != "" && ValidateUsername(u) == nil {
			username = u
		}
		if strings.TrimSpace(cfg.Auth.PasswordHash) != "" {
			passHash = cfg.Auth.PasswordHash
			mustChange = 0
		}
		lang, theme = normalizePrefs(cfg.UI.DefaultLanguage, cfg.UI.DefaultTheme)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	adminID = domain.NewID("usr")
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
		 VALUES (?, ?, 'admin', 'active', ?, ?, ?, ?, ?, ?)`,
		adminID, username, passHash, mustChange, lang, theme, now, now,
	); err != nil {
		return false, "", err
	}

	if _, err := backfillOwner(ctx, tx, adminID); err != nil {
		return false, "", err
	}
	// Revoke all pre-migration sessions that have no user_id.
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ''`); err != nil {
		return false, "", err
	}

	if err := tx.Commit(); err != nil {
		return false, "", err
	}
	return true, adminID, nil
}

func backfillOwner(ctx context.Context, tx *sql.Tx, ownerID string) (bool, error) {
	tables := []string{
		"projects",
		"conversations",
		"memory_entries",
		"tasks",
		"approvals",
		"task_executions",
		"task_reviews",
		"attachments",
		"audit_events",
	}
	anyChanged := false
	for _, tbl := range tables {
		res, err := tx.ExecContext(ctx, "UPDATE "+tbl+" SET user_id = ? WHERE user_id = ''", ownerID)
		if err != nil {
			return false, fmt.Errorf("backfill %s: %w", tbl, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			anyChanged = true
		}
	}
	return anyChanged, nil
}

func (s *Store) scanOne(ctx context.Context, query string, arg any) (*domain.User, error) {
	var u domain.User
	var roleStr, statusStr string
	var mustChange int
	err := s.store.DB().QueryRowContext(ctx, query, arg).Scan(
		&u.ID, &u.Username, &roleStr, &statusStr, &mustChange,
		&u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes,
		&u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	u.Role = domain.UserRole(roleStr)
	u.Status = domain.UserStatus(statusStr)
	u.MustChangePassword = mustChange != 0
	return &u, nil
}

func normalizePrefs(lang, theme string) (string, string) {
	if lang != "en" {
		lang = "ru"
	}
	if theme != "light" && theme != "auto" {
		theme = "dark"
	}
	return lang, theme
}
