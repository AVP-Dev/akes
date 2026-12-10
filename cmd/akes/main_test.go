package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestRestartAfterUpdateRestoresPreviousBinaryOnLaunchFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "akes")
	if err := os.WriteFile(path, []byte("new"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.UpdateRollbackPath(path), []byte("previous"), 0o700); err != nil {
		t.Fatal(err)
	}

	var launches []string
	err := restartAfterUpdate(path, updateTestDatabase(t), nil, nil, func(candidate string, _ []string, env []string) error {
		data, err := os.ReadFile(candidate)
		if err != nil {
			return err
		}
		launches = append(launches, string(data))
		if string(data) == "new" {
			if !strings.Contains(strings.Join(env, "\n"), updateRollbackEnv+"={\"Path\":") {
				t.Fatal("expected trial launch to receive rollback path")
			}
			return errors.New("invalid executable")
		}
		if !strings.Contains(strings.Join(env, "\n"), updateRecoveredEnv+"=1") {
			t.Fatal("expected recovery launch to suppress automatic update retries")
		}
		return nil
	})
	if err != nil || strings.Join(launches, ",") != "new,previous" {
		t.Fatalf("expected to relaunch the previous executable, launches=%v, err=%v", launches, err)
	}
}

func updateTestDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "akes.db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdatedServerRollsBackWhenListenerCannotBind(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "akes.yaml")
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Storage.DBPath = updateTestDatabase(t)
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "akes")
	if err := os.WriteFile(path, []byte("new"), 0o700); err != nil {
		t.Fatal(err)
	}
	backup := app.UpdateRollbackPath(path)
	if err := os.WriteFile(backup, []byte("previous"), 0o700); err != nil {
		t.Fatal(err)
	}
	var launched bool
	argv := []string{path, "serve", "--config", cfgPath, "--listen", listener.Addr().String()}
	version, err := storage.ReadSchemaVersion(context.Background(), cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	rollback := updateRollback{Path: backup, DBPath: cfg.Storage.DBPath, SchemaVersion: version - 1}
	metadata, err := json.Marshal(rollback)
	if err != nil {
		t.Fatal(err)
	}
	err = runStartup(argv, string(metadata), nil, func() (string, error) { return path, nil }, func(string, []string, []string) error {
		t.Fatal("must not start the previous executable against a newer schema")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "database schema changed") {
		t.Fatalf("expected incompatible schema error, got %v", err)
	}

	rollback.SchemaVersion = version
	metadata, err = json.Marshal(rollback)
	if err != nil {
		t.Fatal(err)
	}
	err = runStartup(argv, string(metadata), nil, func() (string, error) { return path, nil }, func(candidate string, args, env []string) error {
		launched = true
		data, err := os.ReadFile(candidate)
		if err != nil || string(data) != "previous" {
			t.Fatalf("expected the restored executable, got %q (%v)", data, err)
		}
		return nil
	})
	if err != nil || !launched {
		t.Fatalf("expected rollback and relaunch, launched=%v, err=%v", launched, err)
	}
}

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
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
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

func TestServeEphemeralPortReadyJSONAndStdinEOFShutdown(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSidecarRunnerProcess$")
	cmd.Env = append(os.Environ(),
		"AKES_TEST_SIDECAR_RUNNER=1",
		"AKES_DATA_DIR="+dir,
	)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	readyCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdoutPipe)
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, `"event":"listening"`) {
				readyCh <- line
				return
			}
		}
	}()

	var readyLine string
	select {
	case readyLine = <-readyCh:
	case <-time.After(15 * time.Second):
		_ = stdinPipe.Close()
		_ = cmd.Process.Kill()
		t.Fatal("timed out waiting for ready JSON line")
	}

	var ready struct {
		Event      string `json:"event"`
		ListenAddr string `json:"listen_addr"`
		URL        string `json:"url"`
		PID        int    `json:"pid"`
	}
	if err := json.Unmarshal([]byte(readyLine), &ready); err != nil {
		_ = stdinPipe.Close()
		t.Fatalf("invalid ready JSON %q: %v", readyLine, err)
	}
	if ready.Event != "listening" || ready.URL == "" || ready.PID <= 0 {
		_ = stdinPipe.Close()
		t.Fatalf("unexpected ready payload: %+v", ready)
	}

	resp, err := http.Get(ready.URL + "/healthz")
	if err != nil {
		_ = stdinPipe.Close()
		t.Fatalf("GET /healthz failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = stdinPipe.Close()
		t.Fatalf("expected 200 OK from /healthz, got %d", resp.StatusCode)
	}

	// Closing stdin must trigger graceful shutdown and clean exit 0.
	_ = stdinPipe.Close()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("expected clean exit on stdin EOF, got: %v", err)
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("timed out waiting for graceful shutdown on stdin EOF")
	}
}

func TestSidecarRunnerProcess(t *testing.T) {
	if os.Getenv("AKES_TEST_SIDECAR_RUNNER") != "1" {
		return
	}
	if err := run([]string{"serve", "--listen", "127.0.0.1:0", "--ready-json", "--shutdown-on-stdin-eof"}); err != nil {
		t.Fatalf("sidecar serve failed: %v", err)
	}
}
