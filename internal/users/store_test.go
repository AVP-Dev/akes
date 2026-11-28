package users

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestUserLifecycleAndLastAdminProtection(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	us := NewStore(st)
	hash, err := security.HashPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}

	admin, err := us.CreateFirstAdmin(ctx, "alice", hash, "en", "dark")
	if err != nil {
		t.Fatalf("CreateFirstAdmin: %v", err)
	}
	if admin.Role != domain.RoleAdmin || admin.Status != domain.UserStatusActive {
		t.Fatalf("unexpected admin: %+v", admin)
	}

	// Second CreateFirstAdmin must fail (bootstrap race/hijack protection).
	if _, err := us.CreateFirstAdmin(ctx, "mallory", hash, "en", "dark"); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("expected ErrAlreadyInitialized, got %v", err)
	}

	// Cannot block the last active admin.
	if err := us.SetStatus(ctx, admin.ID, domain.UserStatusBlocked); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin, got %v", err)
	}

	// Create normal user.
	bob, err := us.CreateUser(ctx, "bob", domain.RoleUser, hash, true, "ru", "light")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	if !bob.MustChangePassword {
		t.Fatal("expected MustChangePassword=true")
	}

	// Block and unblock bob.
	if err := us.SetStatus(ctx, bob.ID, domain.UserStatusBlocked); err != nil {
		t.Fatalf("block bob: %v", err)
	}
	gotBob, err := us.GetByID(ctx, bob.ID)
	if err != nil || gotBob.Status != domain.UserStatusBlocked {
		t.Fatalf("expected bob blocked, got %+v err=%v", gotBob, err)
	}
	if err := us.SetStatus(ctx, bob.ID, domain.UserStatusActive); err != nil {
		t.Fatalf("unblock bob: %v", err)
	}
}

func TestSingleUserMigrationIdempotent(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed legacy single-user data with empty user_id.
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO projects(id, user_id, name, slug, created_at, updated_at) VALUES ('prj_1', '', 'Legacy', 'legacy', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO conversations(id, user_id, title, created_at, updated_at) VALUES ('conv_1', '', 'Chat', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO memory_entries(id, user_id, scope, category, canonical_key, title, content, content_hash, created_at, updated_at, last_accessed_at)
		 VALUES ('mem_1', '', 'user', 'fact', 'k1', 'Title', 'Legacy memory fact', 'h1', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO auth_sessions(id, user_id, token_hash, expires_at, last_seen_at, created_at)
		 VALUES ('ses_old', '', 'oldhash', '2099-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}

	hash, err := security.HashPassword("legacy-owner-password-15")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Auth.Username = "owner"
	cfg.Auth.PasswordHash = hash

	us := NewStore(st)
	migrated, adminID, err := us.MigrateSingleUser(ctx, cfg)
	if err != nil {
		t.Fatalf("MigrateSingleUser: %v", err)
	}
	if !migrated || adminID == "" {
		t.Fatalf("expected migrated=true, got migrated=%v adminID=%q", migrated, adminID)
	}

	// Verify idempotency.
	migrated2, _, err := us.MigrateSingleUser(ctx, cfg)
	if err != nil {
		t.Fatalf("second MigrateSingleUser: %v", err)
	}
	if migrated2 {
		t.Fatal("expected second MigrateSingleUser to be a no-op")
	}

	// Verify legacy session was revoked and data belongs to adminID.
	var sesCount int
	_ = st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM auth_sessions`).Scan(&sesCount)
	if sesCount != 0 {
		t.Fatalf("expected legacy sessions revoked, got %d", sesCount)
	}
	var gotOwner string
	_ = st.DB().QueryRowContext(ctx, `SELECT user_id FROM memory_entries WHERE id = 'mem_1'`).Scan(&gotOwner)
	if gotOwner != adminID {
		t.Fatalf("expected memory owner %s, got %s", adminID, gotOwner)
	}
	var ftsOwner string
	_ = st.DB().QueryRowContext(ctx, `SELECT user_id FROM memory_fts WHERE memory_id = 'mem_1'`).Scan(&ftsOwner)
	if ftsOwner != adminID {
		t.Fatalf("expected memory_fts user_id %s, got %s", adminID, ftsOwner)
	}
}
