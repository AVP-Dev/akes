package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestSetPasswordRejectsArgvAndSupportsStdin(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "akes.yaml")
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}

	// Passing password in argv must be rejected.
	if err := runSetPassword(cfg, cfgPath, []string{"secret-in-argv"}, false, nil); err == nil {
		t.Fatal("expected positional password argument to be rejected")
	}

	// Reading from --stdin succeeds and writes 0600 config.
	if err := runSetPassword(cfg, cfgPath, nil, true, strings.NewReader("strong-stdin-pass-99\n")); err != nil {
		t.Fatalf("set-password --stdin failed: %v", err)
	}
	info, err := os.Stat(cfgPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 config permissions, got mode=%v err=%v", info.Mode().Perm(), err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !security.VerifyPassword("strong-stdin-pass-99", loaded.Auth.PasswordHash) {
		t.Fatal("saved password hash did not verify")
	}
}

func TestDoctorReadsAuthAndConversationProfileFromSQLite(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := loadDoctorDBStatus(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if before.activeUserPasswordSet || before.conversationProfileConfigured {
		t.Fatalf("fresh database unexpectedly reports runtime config: %+v", before)
	}

	now := "2026-12-01T00:00:00Z"
	if _, err := store.DB().Exec(`INSERT INTO users(id,username,role,status,password_hash,created_at,updated_at) VALUES('u1','doctor','admin','active','hash',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO role_profiles(id,user_id,scope_type,scope_id,role_name,connection_id,model_id,updated_at) VALUES('rp1','u1','user','','conversation','conn1','model-1',?)`, now); err != nil {
		t.Fatal(err)
	}
	after, err := loadDoctorDBStatus(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	if !after.activeUserPasswordSet || !after.conversationProfileConfigured {
		t.Fatalf("doctor missed database-backed runtime config: %+v", after)
	}
}

func TestBackupConflictAndRestoreLockGuard(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}

	// Create initial backup
	backupPath := filepath.Join(dir, "backups", "snap.db")
	if err := runBackup(cfg, "", []string{backupPath}, false, false); err != nil {
		t.Fatalf("initial backup failed: %v", err)
	}
	// Conflict without --force must fail
	if err := runBackup(cfg, "", []string{backupPath}, false, false); err == nil {
		t.Fatal("expected backup conflict without --force to fail")
	}
	// With --force succeeds
	if err := runBackup(cfg, "", []string{backupPath}, true, false); err != nil {
		t.Fatalf("forced backup failed: %v", err)
	}

	// Simulate running server holding instance lock -> restore must refuse
	lockFile, err := acquireInstanceLock(cfg.Storage.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRestore(cfg, "", []string{backupPath}, false); err == nil {
		_ = lockFile.Close()
		t.Fatal("expected restore to refuse while instance lock is held")
	}
	_ = lockFile.Close()

	// After lock released, restore succeeds and passes integrity check
	if err := runRestore(cfg, "", []string{backupPath}, false); err != nil {
		t.Fatalf("restore after lock release failed: %v", err)
	}
}

func TestRuntimeOverridesPersistAcrossLoad(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "akes.yaml")
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	cfg.LLM.Chat.ModelID = "custom/test-model"
	cfg.ASR.Enabled = true
	if err := cfg.SaveRuntimeOverrides(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.LLM.Chat.ModelID != "custom/test-model" || !reloaded.ASR.Enabled {
		t.Fatalf("expected runtime overrides to persist, got model=%q asr=%v", reloaded.LLM.Chat.ModelID, reloaded.ASR.Enabled)
	}
}
