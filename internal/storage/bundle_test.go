package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullBackupAndRestoreCleanEnvironment(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "akes.db")
	srcAtt := filepath.Join(srcDir, "attachments")
	srcArt := filepath.Join(srcDir, "artifacts")
	srcWS := filepath.Join(srcDir, "workspaces")
	_ = os.MkdirAll(srcAtt, 0o750)
	_ = os.MkdirAll(srcArt, 0o750)
	_ = os.MkdirAll(filepath.Join(srcWS, "tsk_1"), 0o750)

	store, err := Open(srcDB)
	if err != nil {
		t.Fatal(err)
	}
	store.RecordAudit(ctx, "test", "seed", "admin", "db", "1", "ok", nil)

	if err := os.WriteFile(filepath.Join(srcAtt, "img.png"), []byte("pngdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcArt, "diff.patch"), []byte("+hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcWS, "tsk_1", "wip.txt"), []byte("wip"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(srcDir, "akes.yaml")
	secretVal := "secret" + "123456"
	apiVal := "nvapi-" + "synthetic-key"
	if err := os.WriteFile(cfgPath, []byte("auth:\n  username: admin\n  session_secret: "+secretVal+"\nllm:\n  chat:\n    api_key: "+apiVal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "akes.runtime.yaml"), []byte("default_executor: native\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	bundlePath := filepath.Join(srcDir, "backups", "full.tar.gz")
	manifest, err := store.CreateFullBackup(ctx, FullBackupOptions{
		DestPath:       bundlePath,
		DataDir:        srcDir,
		AttachmentsDir: srcAtt,
		ArtifactsDir:   srcArt,
		WorkspacesDir:  srcWS,
		ConfigPath:     cfgPath,
		AppVersion:     "0.1.0",
	})
	_ = store.Close()
	if err != nil {
		t.Fatalf("CreateFullBackup failed: %v", err)
	}
	if !manifest.IncludesConfig || manifest.IncludesSecrets || len(manifest.Files) < 5 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Restore into a completely clean environment
	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "akes.db")
	dstAtt := filepath.Join(dstDir, "attachments")
	dstArt := filepath.Join(dstDir, "artifacts")
	dstWS := filepath.Join(dstDir, "workspaces")
	dstCfg := filepath.Join(dstDir, "akes.yaml")

	restoredManifest, err := RestoreFullBackup(ctx, FullRestoreOptions{
		BundlePath:     bundlePath,
		DBPath:         dstDB,
		DataDir:        dstDir,
		AttachmentsDir: dstAtt,
		ArtifactsDir:   dstArt,
		WorkspacesDir:  dstWS,
		ConfigPath:     dstCfg,
	})
	if err != nil {
		t.Fatalf("RestoreFullBackup failed: %v", err)
	}
	if restoredManifest.FormatVersion != BundleFormatVersion {
		t.Fatalf("unexpected restored format version: %d", restoredManifest.FormatVersion)
	}

	// Verify restored DB, attachment, artifact, workspace, runtime yaml, and secret stripping
	rStore, err := Open(dstDB)
	if err != nil {
		t.Fatal(err)
	}
	defer rStore.Close()
	var audCount int
	if err := rStore.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE category='test'`).Scan(&audCount); err != nil || audCount != 1 {
		t.Fatalf("expected restored audit event, got count=%d err=%v", audCount, err)
	}
	if b, err := os.ReadFile(filepath.Join(dstAtt, "img.png")); err != nil || string(b) != "pngdata" {
		t.Fatalf("missing restored attachment: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dstArt, "diff.patch")); err != nil || string(b) != "+hello\n" {
		t.Fatalf("missing restored artifact: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dstWS, "tsk_1", "wip.txt")); err != nil || string(b) != "wip" {
		t.Fatalf("missing restored workspace: %v", err)
	}
	if b, err := os.ReadFile(dstCfg); err != nil || strings.Contains(string(b), apiVal) || strings.Contains(string(b), secretVal) {
		t.Fatalf("secrets must be stripped by default from backup config, got %q err=%v", string(b), err)
	}
}
