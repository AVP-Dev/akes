package storage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullBackupAndRestoreCleanEnvironment(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "akes.db")
	srcAtt := filepath.Join(srcDir, "attachments")
	srcRepo := filepath.Join(srcDir, "repositories")
	srcArt := filepath.Join(srcDir, "artifacts")
	srcWS := filepath.Join(srcDir, "workspaces")
	_ = os.MkdirAll(srcAtt, 0o750)
	_ = os.MkdirAll(srcRepo, 0o750)
	_ = os.MkdirAll(srcArt, 0o750)
	_ = os.MkdirAll(filepath.Join(srcWS, "tsk_1"), 0o750)

	// Create a local-only git repository (no remote) with committed + uncommitted changes.
	localRepo := filepath.Join(srcRepo, "local-only-proj")
	_ = os.MkdirAll(localRepo, 0o750)
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", localRepo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@akes.local")
	runGit("config", "user.name", "AKES Test")
	if err := os.WriteFile(filepath.Join(localRepo, "README.md"), []byte("# local repo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial local commit")
	if err := os.WriteFile(filepath.Join(localRepo, "dirty.txt"), []byte("uncommitted work\n"), 0o600); err != nil {
		t.Fatal(err)
	}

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
		DestPath:        bundlePath,
		DataDir:         srcDir,
		AttachmentsDir:  srcAtt,
		RepositoriesDir: srcRepo,
		ArtifactsDir:    srcArt,
		WorkspacesDir:   srcWS,
		ConfigPath:      cfgPath,
		AppVersion:      "0.1.0",
	})
	_ = store.Close()
	if err != nil {
		t.Fatalf("CreateFullBackup failed: %v", err)
	}
	if !manifest.IncludesConfig || manifest.IncludesSecrets || len(manifest.Files) < 6 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Restore into a completely clean environment
	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "akes.db")
	dstAtt := filepath.Join(dstDir, "attachments")
	dstRepo := filepath.Join(dstDir, "repositories")
	dstArt := filepath.Join(dstDir, "artifacts")
	dstWS := filepath.Join(dstDir, "workspaces")
	dstCfg := filepath.Join(dstDir, "akes.yaml")

	restoredManifest, err := RestoreFullBackup(ctx, FullRestoreOptions{
		BundlePath:      bundlePath,
		DBPath:          dstDB,
		DataDir:         dstDir,
		AttachmentsDir:  dstAtt,
		RepositoriesDir: dstRepo,
		ArtifactsDir:    dstArt,
		WorkspacesDir:   dstWS,
		ConfigPath:      dstCfg,
	})
	if err != nil {
		t.Fatalf("RestoreFullBackup failed: %v", err)
	}
	if restoredManifest.FormatVersion != BundleFormatVersion {
		t.Fatalf("unexpected restored format version: %d", restoredManifest.FormatVersion)
	}

	// Verify restored DB, attachment, repository (with git history & uncommitted file), artifact, workspace, and secret stripping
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
	if b, err := os.ReadFile(filepath.Join(dstRepo, "local-only-proj", "dirty.txt")); err != nil || string(b) != "uncommitted work\n" {
		t.Fatalf("missing restored uncommitted repo file: %v", err)
	}
	statusOut, err := exec.Command("git", "-C", filepath.Join(dstRepo, "local-only-proj"), "status", "--porcelain").CombinedOutput()
	if err != nil || !strings.Contains(string(statusOut), "dirty.txt") {
		t.Fatalf("expected restored local git repo with dirty.txt, got %q err=%v", string(statusOut), err)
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

func TestRestoreFullBackupRollbackOnCommitFailure(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "akes.db")
	srcAtt := filepath.Join(srcDir, "attachments")
	srcRepo := filepath.Join(srcDir, "repositories")
	_ = os.MkdirAll(srcAtt, 0o750)
	_ = os.MkdirAll(srcRepo, 0o750)

	s1, err := Open(srcDB)
	if err != nil {
		t.Fatal(err)
	}
	s1.RecordAudit(ctx, "backup_marker", "new", "admin", "db", "1", "ok", nil)
	_ = s1.Close()
	_ = os.WriteFile(filepath.Join(srcAtt, "att.txt"), []byte("new-attachment"), 0o600)
	_ = os.WriteFile(filepath.Join(srcRepo, "repo.txt"), []byte("new-repo"), 0o600)

	bundlePath := filepath.Join(srcDir, "bundle.tar.gz")
	s1, _ = Open(srcDB)
	_, err = s1.CreateFullBackup(ctx, FullBackupOptions{
		DestPath:        bundlePath,
		DataDir:         srcDir,
		AttachmentsDir:  srcAtt,
		RepositoriesDir: srcRepo,
	})
	_ = s1.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Target environment already has live DB and files that must remain intact on rollback.
	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "akes.db")
	dstAtt := filepath.Join(dstDir, "attachments")
	dstRepo := filepath.Join(dstDir, "repositories")
	_ = os.MkdirAll(dstAtt, 0o750)
	_ = os.MkdirAll(dstRepo, 0o750)

	liveStore, err := Open(dstDB)
	if err != nil {
		t.Fatal(err)
	}
	liveStore.RecordAudit(ctx, "live_marker", "old", "admin", "db", "1", "ok", nil)
	_ = liveStore.Close()
	_ = os.WriteFile(filepath.Join(dstAtt, "att.txt"), []byte("old-attachment"), 0o600)
	_ = os.WriteFile(filepath.Join(dstRepo, "repo.txt"), []byte("old-repo"), 0o600)

	// Simulate leftover stale staging artifact from an interrupted restore.
	_ = os.WriteFile(dstDB+".restore.new.123", []byte("stale"), 0o600)

	testRestoreCommitHook = func(targetPath string) error {
		if targetPath == dstRepo {
			return errors.New("simulated disk failure during repository swap")
		}
		return nil
	}
	defer func() { testRestoreCommitHook = nil }()

	_, err = RestoreFullBackup(ctx, FullRestoreOptions{
		BundlePath:      bundlePath,
		DBPath:          dstDB,
		DataDir:         dstDir,
		AttachmentsDir:  dstAtt,
		RepositoriesDir: dstRepo,
	})
	if err == nil {
		t.Fatal("expected RestoreFullBackup to fail when commit hook fails")
	}

	// Verify DB rolled back to old live_marker (not new backup_marker).
	checkStore, err := Open(dstDB)
	if err != nil {
		t.Fatalf("failed to reopen rolled-back DB: %v", err)
	}
	defer checkStore.Close()
	var oldCnt, newCnt int
	_ = checkStore.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE category='live_marker'`).Scan(&oldCnt)
	_ = checkStore.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE category='backup_marker'`).Scan(&newCnt)
	if oldCnt != 1 || newCnt != 0 {
		t.Fatalf("DB was not rolled back cleanly: oldCnt=%d newCnt=%d", oldCnt, newCnt)
	}
	if b, err := os.ReadFile(filepath.Join(dstAtt, "att.txt")); err != nil || string(b) != "old-attachment" {
		t.Fatalf("attachments were not rolled back: got=%q err=%v", string(b), err)
	}
	if b, err := os.ReadFile(filepath.Join(dstRepo, "repo.txt")); err != nil || string(b) != "old-repo" {
		t.Fatalf("repositories were not rolled back: got=%q err=%v", string(b), err)
	}
}

func TestRestoreFullBackupCrashRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "akes.db")
	attDir := filepath.Join(dir, "attachments")
	_ = os.MkdirAll(attDir, 0o750)

	// Seed original live DB and attachment.
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	s.RecordAudit(ctx, "live_marker", "orig", "admin", "db", "1", "ok", nil)
	_ = s.Close()
	_ = os.WriteFile(filepath.Join(attDir, "orig.txt"), []byte("orig"), 0o600)

	// Simulate an interrupted restore mid-commit:
	// DB was moved to bakPath and replaced by newDB, attachments was moved to bakAtt but newAtt wasn't moved yet.
	bakDB := dbPath + ".restore.bak.999.0"
	newDB := dbPath + ".restore.new.999"
	if err := os.Rename(dbPath, bakDB); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("corrupt-or-partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	bakAtt := attDir + ".restore.bak.999.1"
	newAtt := attDir + ".restore.new-999"
	if err := os.Rename(attDir, bakAtt); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(newAtt, 0o750)

	j := restoreJournal{
		Phase: "committing",
		Entries: []restoreJournalEntry{
			{TargetPath: dbPath, BackupPath: bakDB, NewPath: newDB, HadOrig: true},
			{TargetPath: attDir, BackupPath: bakAtt, NewPath: newAtt, HadOrig: true},
		},
	}
	if err := writeRestoreJournal(restoreJournalPath(dbPath), j); err != nil {
		t.Fatal(err)
	}

	// Opening the store must automatically recover the interrupted restore.
	recovered, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open after crash failed: %v", err)
	}
	defer recovered.Close()

	var count int
	if err := recovered.DB().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE category='live_marker'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected original DB restored after crash, count=%d err=%v", count, err)
	}
	if b, err := os.ReadFile(filepath.Join(attDir, "orig.txt")); err != nil || string(b) != "orig" {
		t.Fatalf("expected original attachment dir restored after crash, got %q err=%v", string(b), err)
	}
	if _, err := os.Stat(restoreJournalPath(dbPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected restore journal to be removed after recovery, err=%v", err)
	}
}
