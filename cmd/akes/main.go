package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execruntime"
	"github.com/AVP-Dev/akes/internal/hybrid"
	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
)

const updateRollbackEnv = "AKES_INTERNAL_UPDATE_ROLLBACK"
const updateRecoveredEnv = "AKES_INTERNAL_UPDATE_RECOVERED"

type updateRollback struct {
	Path          string
	DBPath        string
	SchemaVersion int
}

func main() {
	rollback := os.Getenv(updateRollbackEnv)
	_ = os.Unsetenv(updateRollbackEnv)
	if err := runStartup(os.Args, rollback, os.Environ(), os.Executable, execUpdatedBinary); err != nil {
		fmt.Fprintf(os.Stderr, "akes: %v\n", err)
		os.Exit(1)
	}
}

func runStartup(argv []string, rollbackData string, env []string, executable func() (string, error), launch func(string, []string, []string) error) error {
	if rollbackData == "" {
		return run(argv[1:])
	}
	var rollback updateRollback
	if err := json.Unmarshal([]byte(rollbackData), &rollback); err != nil {
		return fmt.Errorf("decode update rollback metadata: %w", err)
	}
	ready := false
	err := runWithReady(argv[1:], func() { ready = true })
	if err == nil || ready {
		return err
	}
	path, pathErr := executable()
	if pathErr == nil {
		path, pathErr = filepath.EvalSymlinks(path)
	}
	if pathErr != nil {
		return errors.Join(err, fmt.Errorf("resolve executable for rollback: %w", pathErr))
	}
	rollbackDir, rollbackDirErr := filepath.EvalSymlinks(filepath.Dir(rollback.Path))
	if rollbackDirErr != nil {
		return errors.Join(err, fmt.Errorf("resolve update rollback directory: %w", rollbackDirErr))
	}
	rollbackBase := filepath.Base(rollback.Path)
	if rollbackDir != filepath.Dir(path) || !strings.HasPrefix(rollbackBase, filepath.Base(path)+".rollback-pre-v") {
		return errors.Join(err, fmt.Errorf("invalid update rollback path"))
	}
	rollbackPath := filepath.Join(rollbackDir, rollbackBase)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	version, schemaErr := storage.ReadSchemaVersion(ctx, rollback.DBPath)
	if schemaErr != nil {
		return errors.Join(err, fmt.Errorf("verify database before rollback: %w", schemaErr))
	}
	if version != rollback.SchemaVersion {
		return errors.Join(err, fmt.Errorf("database schema changed from %d to %d; restore a compatible backup before restarting the previous release", rollback.SchemaVersion, version))
	}
	return restoreAndRestart(path, rollbackPath, argv, env, launch, fmt.Errorf("updated server failed before readiness: %w", err))
}

func run(args []string) error {
	return runWithReady(args, nil)
}

func runWithReady(args []string, onReady func()) error {
	sub := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub = args[0]
		args = args[1:]
	}
	if sub == "bridge" {
		return runBridge(args)
	}

	fs := flag.NewFlagSet("akes "+sub, flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "path to akes.yaml")
	appMode := fs.String("mode", defaultAppMode(), "deployment mode: server or desktop")
	listenOverride := ""
	readyJSON := false
	shutdownOnStdinEOF := false
	forceFlag := false
	includeSecretsFlag := false
	stdinFlag := false
	userFlag := ""
	if sub == "serve" {
		fs.StringVar(&listenOverride, "listen", "", "override server.listen_addr (supports 127.0.0.1:0 ephemeral port)")
		fs.BoolVar(&readyJSON, "ready-json", false, "emit one JSON readiness line to stdout once HTTP listener is bound")
		fs.BoolVar(&shutdownOnStdinEOF, "shutdown-on-stdin-eof", false, "shut down gracefully when stdin reaches EOF (for desktop sidecar supervision)")
	}
	if sub == "backup" {
		fs.BoolVar(&forceFlag, "force", false, "overwrite destination backup file if it already exists")
		fs.BoolVar(&includeSecretsFlag, "include-secrets", false, "include secret values in backed-up config (discouraged)")
	}
	if sub == "set-password" {
		fs.BoolVar(&stdinFlag, "stdin", false, "read new password from stdin without interactive prompt")
		fs.StringVar(&userFlag, "user", "", "target username in SQLite users table")
	}
	if sub == "cli-login" {
		fs.StringVar(&userFlag, "user", "", "target username in SQLite users table")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	explicitConfig := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicitConfig = true
		}
	})
	resolvedCfgPath := *cfgPath
	var desktopDataDir string
	if strings.EqualFold(strings.TrimSpace(*appMode), "desktop") {
		dCfgDir, dDataDir, dErr := oscompat.ResolveDesktopDirs("AKES")
		if dErr != nil {
			return fmt.Errorf("resolve desktop directories: %w", dErr)
		}
		if (!explicitConfig && strings.TrimSpace(os.Getenv("AKES_CONFIG")) == "") || resolvedCfgPath == "" {
			resolvedCfgPath = filepath.Join(dCfgDir, "akes.yaml")
		}
		if strings.TrimSpace(os.Getenv("AKES_DATA_DIR")) == "" {
			desktopDataDir = dDataDir
		}
	}

	cfg, err := config.Load(resolvedCfgPath)
	if err != nil {
		return err
	}
	modeClean := strings.ToLower(strings.TrimSpace(*appMode))
	if modeClean != "desktop" {
		modeClean = "server"
	}
	cfg.Server.RuntimeMode = modeClean
	if sub == "serve" && modeClean == "desktop" {
		if tok := strings.TrimSpace(os.Getenv("AKES_DESKTOP_HANDOFF_TOKEN")); tok != "" {
			cfg.Server.DesktopHandoffToken = tok
			_ = os.Unsetenv("AKES_DESKTOP_HANDOFF_TOKEN")
		}
	}
	if desktopDataDir != "" && (cfg.Storage.DataDir == "data" || cfg.Storage.DataDir == "./data") {
		cfg.Storage.DataDir = desktopDataDir
		cfg.Storage.DBPath = ""
		cfg.Storage.AttachmentsDir = ""
		cfg.Storage.RepositoriesDir = ""
		cfg.Storage.WorkspacesDir = ""
		cfg.Storage.ArtifactsDir = ""
		cfg.Storage.LogsDir = ""
		cfg.Storage.BackupsDir = ""
		cfg.ResolveStoragePaths()
	}
	if strings.TrimSpace(listenOverride) != "" {
		cfg.Server.ListenAddr = strings.TrimSpace(listenOverride)
	}
	if err := cfg.EnsureStorageDirs(); err != nil {
		return err
	}

	switch sub {
	case "serve":
		return runServe(cfg, resolvedCfgPath, serveOptions{
			ReadyJSON:          readyJSON,
			ShutdownOnStdinEOF: shutdownOnStdinEOF,
			onReady:            onReady,
		})
	case "health":
		return runHealth(cfg)
	case "backup":
		return runBackup(cfg, resolvedCfgPath, fs.Args(), forceFlag, includeSecretsFlag)
	case "restore":
		return runRestore(cfg, resolvedCfgPath, fs.Args(), forceFlag)
	case "doctor":
		return runDoctor(cfg, resolvedCfgPath)
	case "set-password":
		return runSetPasswordForUser(cfg, resolvedCfgPath, userFlag, fs.Args(), stdinFlag, os.Stdin)
	case "cli-login":
		return runCLILogin(cfg, userFlag, fs.Args())
	default:
		return fmt.Errorf("unknown command %q (supported: serve, bridge, health, backup, restore, doctor, set-password, cli-login)", sub)
	}
}

func defaultAppMode() string {
	if v := strings.TrimSpace(os.Getenv("AKES_APP_MODE")); v != "" {
		return v
	}
	return "server"
}

func defaultConfigPath() string {
	if v := os.Getenv("AKES_CONFIG"); v != "" {
		return v
	}
	if _, err := os.Stat("akes.yaml"); err == nil {
		return "akes.yaml"
	}
	return ""
}

type serveOptions struct {
	ReadyJSON          bool
	ShutdownOnStdinEOF bool
	onReady            func()
}

func acquireInstanceLock(dataDir string) (*oscompat.FileLock, error) {
	return oscompat.AcquireFileLock(filepath.Join(dataDir, "akes.lock"))
}

func runServe(cfg *config.Config, cfgPath string, opts serveOptions) error {
	lockFile, err := acquireInstanceLock(cfg.Storage.DataDir)
	if err != nil {
		return err
	}
	releaseLock := func() {
		if lockFile != nil {
			_ = lockFile.Release()
			lockFile = nil
		}
	}
	defer releaseLock()

	application, err := app.New(cfg, cfgPath)
	if err != nil {
		return err
	}
	var closeOnce sync.Once
	closeApp := func() {
		closeOnce.Do(func() {
			application.Close()
		})
	}
	defer closeApp()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var restartMu sync.Mutex
	var restartExecPath string
	application.SetRestartHook(func(execPath string) {
		restartMu.Lock()
		restartExecPath = execPath
		restartMu.Unlock()
		stop()
	})
	if os.Getenv(updateRecoveredEnv) == "1" {
		application.SuspendAutomaticUpdates()
	}
	if opts.ShutdownOnStdinEOF {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	}

	ln, err := net.Listen("tcp", cfg.Server.ListenAddr)
	if err != nil {
		return err
	}
	defer ln.Close()
	actualAddr := ln.Addr().String()

	if opts.onReady != nil {
		healthCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := application.Store.QuickHealthCheck(healthCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("updated server database health: %w", err)
		}
	}
	if err := application.Start(ctx); err != nil {
		return err
	}
	if opts.onReady != nil {
		opts.onReady()
	}

	httpServer := &http.Server{
		Addr:              actualAddr,
		Handler:           application.Web.Handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	build := buildinfo.Current()
	application.Logger.Info(ctx, "AKES server starting",
		"version", build.Version,
		"build_commit", build.BuildCommit,
		"build_date", build.BuildDate,
		"build_modified", build.BuildModified,
		"listen_addr", actualAddr,
		"sandbox_detected", string(security.DetectSandbox(cfg.Execution.SandboxMode)),
	)
	if opts.ReadyJSON {
		readyPayload, _ := json.Marshal(map[string]any{
			"event":       "listening",
			"listen_addr": actualAddr,
			"url":         "http://" + actualAddr,
			"pid":         os.Getpid(),
			"version":     build.Version,
		})
		fmt.Println(string(readyPayload))
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		application.Logger.Info(context.Background(), "AKES server shutting down gracefully")
		application.Web.CloseAllStreams()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := httpServer.Shutdown(shutdownCtx)
		if err != nil {
			_ = httpServer.Close()
		}
		releaseLock()
		restartMu.Lock()
		targetExec := restartExecPath
		restartMu.Unlock()
		if targetExec != "" {
			application.Logger.Info(context.Background(), "restarting updated binary in place", "exec_path", targetExec)
		}
		closeApp()
		if targetExec != "" {
			if restartErr := restartAfterUpdate(targetExec, cfg.Storage.DBPath, os.Args, os.Environ(), execUpdatedBinary); restartErr != nil {
				return restartErr
			}
		}
		return err
	}
}

func restartAfterUpdate(path, dbPath string, argv, env []string, launch func(string, []string, []string) error) error {
	rollbackPath := app.UpdateRollbackPath(path)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	version, err := storage.ReadSchemaVersion(ctx, dbPath)
	if err != nil {
		return restoreAndRestart(path, rollbackPath, argv, env, launch, fmt.Errorf("read pre-update database schema: %w", err))
	}
	rollbackData, err := json.Marshal(updateRollback{Path: rollbackPath, DBPath: dbPath, SchemaVersion: version})
	if err != nil {
		return restoreAndRestart(path, rollbackPath, argv, env, launch, fmt.Errorf("encode update rollback metadata: %w", err))
	}
	updateEnv := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, updateRecoveredEnv+"=") && !strings.HasPrefix(entry, updateRollbackEnv+"=") {
			updateEnv = append(updateEnv, entry)
		}
	}
	updateEnv = append(updateEnv, updateRollbackEnv+"="+string(rollbackData))
	err = launch(path, argv, updateEnv)
	if err == nil {
		return nil
	}
	return restoreAndRestart(path, rollbackPath, argv, env, launch, fmt.Errorf("restart updated binary %s: %w", path, err))
}

func restoreAndRestart(path, rollbackPath string, argv, env []string, launch func(string, []string, []string) error, updateErr error) error {
	if err := os.Rename(rollbackPath, path); err != nil {
		return errors.Join(updateErr, fmt.Errorf("restore previous binary: %w", err))
	}
	fmt.Fprintf(os.Stderr, "akes: %v; restarting the previous version\n", updateErr)
	recoveredEnv := append(append([]string(nil), env...), updateRecoveredEnv+"=1")
	if err := launch(path, argv, recoveredEnv); err != nil {
		return errors.Join(updateErr, fmt.Errorf("restart previous binary: %w", err))
	}
	return nil
}

func runHealth(cfg *config.Config) error {
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.IntegrityCheck(context.Background()); err != nil {
		return err
	}
	build := buildinfo.Current()
	fmt.Printf("ok version=%s commit=%s build_date=%s modified=%s db=%s\n", build.Version, build.BuildCommit, build.BuildDate, build.BuildModified, cfg.Storage.DBPath)
	return nil
}

func runBackup(cfg *config.Config, cfgPath string, args []string, force, includeSecrets bool) error {
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	dest := filepath.Join(cfg.Storage.BackupsDir, fmt.Sprintf("akes-backup-%s.tar.gz", time.Now().UTC().Format("20060102-150405")))
	if len(args) > 0 && args[0] != "" {
		dest = args[0]
	}

	if err := checkBackupFreeSpace(cfg.Storage.DBPath, filepath.Dir(dest)); err != nil {
		return err
	}

	if strings.HasSuffix(dest, ".db") {
		if err := store.BackupSnapshotWithOptions(context.Background(), dest, force); err != nil {
			return err
		}
		fmt.Printf("backup created (SQLite-only snapshot verified): %s\n", dest)
		return nil
	}

	manifest, err := store.CreateFullBackup(context.Background(), storage.FullBackupOptions{
		DestPath:        dest,
		DataDir:         cfg.Storage.DataDir,
		AttachmentsDir:  cfg.Storage.AttachmentsDir,
		RepositoriesDir: cfg.Storage.RepositoriesDir,
		ArtifactsDir:    cfg.Storage.ArtifactsDir,
		WorkspacesDir:   cfg.Storage.WorkspacesDir,
		ConfigPath:      cfgPath,
		AppVersion:      web.Version,
		IncludeSecrets:  includeSecrets,
		Overwrite:       force,
	})
	if err != nil {
		return err
	}
	fmt.Printf("full backup bundle created & verified (%d files, secrets_included=%v): %s\n", len(manifest.Files), manifest.IncludesSecrets, dest)
	return nil
}

func checkBackupFreeSpace(dbPath, destDir string) error {
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return err
	}
	var need int64
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if info, err := os.Stat(p); err == nil {
			need += info.Size()
		}
	}
	need += 4 * 1024 * 1024 // headroom for VACUUM INTO
	if avail, err := oscompat.AvailableDiskBytes(destDir); err == nil && avail > 0 && avail < need {
		return fmt.Errorf("insufficient disk space in %s: available=%d bytes, required>=%d bytes", destDir, avail, need)
	}
	return nil
}

func runRestore(cfg *config.Config, cfgPath string, args []string, force bool) error {
	if len(args) < 1 || args[0] == "" {
		return errors.New("usage: akes restore <backup-bundle-or-db-path>")
	}
	// Refuse to overwrite database while `akes serve` is active.
	lockFile, err := acquireInstanceLock(cfg.Storage.DataDir)
	if err != nil {
		return fmt.Errorf("cannot restore while AKES server is running; stop the service first (%w)", err)
	}
	defer func() {
		_ = lockFile.Release()
	}()

	src := args[0]
	if strings.HasSuffix(src, ".tar.gz") || strings.HasSuffix(src, ".tgz") {
		manifest, err := storage.RestoreFullBackup(context.Background(), storage.FullRestoreOptions{
			BundlePath:      src,
			DBPath:          cfg.Storage.DBPath,
			DataDir:         cfg.Storage.DataDir,
			AttachmentsDir:  cfg.Storage.AttachmentsDir,
			RepositoriesDir: cfg.Storage.RepositoriesDir,
			ArtifactsDir:    cfg.Storage.ArtifactsDir,
			WorkspacesDir:   cfg.Storage.WorkspacesDir,
			ConfigPath:      cfgPath,
			OverwriteCfg:    force,
		})
		if err != nil {
			return err
		}
		fmt.Printf("restored full backup bundle (%d files, format=%d) from %s\n", len(manifest.Files), manifest.FormatVersion, src)
		return nil
	}
	checkStore, err := storage.Open(src)
	if err != nil {
		return fmt.Errorf("invalid backup db: %w", err)
	}
	if err := checkStore.IntegrityCheck(context.Background()); err != nil {
		_ = checkStore.Close()
		return fmt.Errorf("backup integrity check failed: %w", err)
	}
	_ = checkStore.Close()
	_ = os.Remove(src + "-wal")
	_ = os.Remove(src + "-shm")

	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	tmp := cfg.Storage.DBPath + ".restore.tmp"
	dstFile, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := dstFile.Sync(); err != nil {
		_ = dstFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := dstFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	_ = os.Remove(cfg.Storage.DBPath + "-wal")
	_ = os.Remove(cfg.Storage.DBPath + "-shm")
	if err := os.Rename(tmp, cfg.Storage.DBPath); err != nil {
		return err
	}

	restoredStore, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return fmt.Errorf("reopen restored db: %w", err)
	}
	if err := restoredStore.IntegrityCheck(context.Background()); err != nil {
		_ = restoredStore.Close()
		return fmt.Errorf("post-restore integrity check failed: %w", err)
	}
	_ = restoredStore.Close()

	fmt.Printf("restored and verified database from %s to %s\n", src, cfg.Storage.DBPath)
	return nil
}

func runDoctor(cfg *config.Config, cfgPath string) error {
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.IntegrityCheck(context.Background()); err != nil {
		return err
	}
	dbStatus, err := loadDoctorDBStatus(context.Background(), store)
	if err != nil {
		return fmt.Errorf("load database-backed runtime status: %w", err)
	}
	sb := security.DetectSandbox(cfg.Execution.SandboxMode)
	gitOut, _ := exec.Command("git", "--version").Output()
	agentMgr := agents.NewManager(store, cfg.Execution.GenericAgents)
	statuses := agentMgr.DetectAll(context.Background())
	var availAgents []string
	for _, st := range statuses {
		if st.Available {
			availAgents = append(availAgents, st.Name)
		}
	}

	build := buildinfo.Current()
	fmt.Printf("AKES Doctor v%s commit=%s build_date=%s modified=%s\n", build.Version, build.BuildCommit, build.BuildDate, build.BuildModified)
	fmt.Printf("  DB: ok (%s)\n", cfg.Storage.DBPath)
	if cfgPath != "" {
		if info, err := os.Stat(cfgPath); err == nil {
			perm := info.Mode().Perm()
			permStatus := "ok"
			if perm&0o077 != 0 {
				permStatus = fmt.Sprintf("WARNING (mode %04o; recommend chmod 600)", perm)
			}
			fmt.Printf("  Config: %s (%s)\n", cfgPath, permStatus)
		}
	}
	fmt.Printf("  Sandbox: %q (allow_unisolated=%v)\n", sb, cfg.Execution.AllowUnisolated)
	execCaps := execruntime.ProbeCapabilities(context.Background(), execruntime.ProbeOptions{
		Enabled:         cfg.Execution.CodeExecutionEnabled(),
		SandboxRequired: cfg.Sandbox.IsRequired(),
		SandboxBackend:  cfg.Sandbox.EffectiveBackend(cfg.Execution.SandboxMode),
		AllowUnisolated: cfg.Execution.AllowUnisolated,
		NetworkAccess:   cfg.Execution.CodeExecutionNetworkAccess(),
		DockerImage:     cfg.Execution.DockerSandboxImage,
		DataDir:         cfg.Storage.DataDir,
		ConfigPath:      cfgPath,
	})
	fmt.Printf("  Code Execution: enabled=%v available=%v sandbox=%s verified=%v python=%v go=%v bash=%v\n",
		execCaps.ExecutionEnabled, execCaps.ExecutionAvailable, execCaps.SandboxBackend, execCaps.SandboxVerified,
		execCaps.Languages[execruntime.LangPython].Available,
		execCaps.Languages[execruntime.LangGo].Available,
		execCaps.Languages[execruntime.LangBash].Available,
	)
	if execCaps.SandboxError != "" {
		fmt.Printf("  Code Execution Sandbox Note: %s\n", execCaps.SandboxError)
	}
	fmt.Printf("  Git: %s\n", strings.TrimSpace(string(gitOut)))
	fmt.Printf("  Available Agents: %v\n", availAgents)
	fmt.Printf("  Storage Usage: %d / %d bytes\n", storage.DirSize(cfg.Storage.DataDir), cfg.Storage.MaxStorageBytes)
	chatStatus := "not configured"
	if dbStatus.conversationProfileConfigured || (cfg.LLM.Chat.ModelID != "" && cfg.LLM.Chat.BaseURL != "") {
		chatStatus = "configured"
	}
	fmt.Printf("  LLM Chat: %s\n", chatStatus)
	fmt.Printf("  ASR Enabled: %v\n", cfg.ASR.Enabled)
	fmt.Printf("  Auth Password Set: %v\n", dbStatus.activeUserPasswordSet || cfg.Auth.PasswordHash != "")
	return nil
}

type doctorDBStatus struct {
	conversationProfileConfigured bool
	activeUserPasswordSet         bool
}

func loadDoctorDBStatus(ctx context.Context, store *storage.Store) (doctorDBStatus, error) {
	var status doctorDBStatus
	if err := store.DB().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM role_profiles rp
			JOIN users u ON u.id = rp.user_id
			WHERE u.status = 'active' AND rp.role_name = 'conversation'
			  AND (rp.connection_id <> '' OR rp.model_id <> '' OR rp.executor_name <> '')
		)`).Scan(&status.conversationProfileConfigured); err != nil {
		return doctorDBStatus{}, err
	}
	if err := store.DB().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM users
			WHERE status = 'active' AND trim(password_hash) <> ''
		)`).Scan(&status.activeUserPasswordSet); err != nil {
		return doctorDBStatus{}, err
	}
	return status, nil
}

func runSetPassword(cfg *config.Config, cfgPath string, args []string, fromStdin bool, stdin io.Reader) error {
	return runSetPasswordForUser(cfg, cfgPath, "", args, fromStdin, stdin)
}

func runSetPasswordForUser(cfg *config.Config, cfgPath, targetUsername string, args []string, fromStdin bool, stdin io.Reader) error {
	if len(args) > 0 {
		return errors.New("passing password as a command-line argument is disabled to protect shell history and process list; run without arguments for an interactive prompt or pipe via --stdin")
	}

	var secretInput string
	if fromStdin {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && line == "" {
			return fmt.Errorf("read password from stdin: %w", err)
		}
		secretInput = strings.TrimRight(line, "\r\n")
	} else {
		p1, err := readPasswordNoEcho("New password (min 8 chars): ")
		if err != nil {
			return fmt.Errorf("read password from tty (use --stdin for non-interactive input): %w", err)
		}
		p2, err := readPasswordNoEcho("Confirm password: ")
		if err != nil {
			return fmt.Errorf("read password confirmation: %w", err)
		}
		if p1 != p2 {
			return errors.New("passwords do not match")
		}
		secretInput = p1
	}

	hash, err := security.HashPassword(secretInput)
	if err != nil {
		return err
	}

	store, sErr := storage.Open(cfg.Storage.DBPath)
	if sErr == nil {
		defer store.Close()
		uStore := users.NewStore(store)
		ctx := context.Background()
		if cnt, cErr := uStore.Count(ctx); cErr == nil && cnt > 0 {
			var targetUser *domain.User
			if strings.TrimSpace(targetUsername) != "" {
				u, gErr := uStore.GetByUsername(ctx, targetUsername)
				if gErr != nil {
					return fmt.Errorf("user %q not found: %w", targetUsername, gErr)
				}
				targetUser = u
			} else {
				all, lErr := uStore.List(ctx)
				if lErr != nil {
					return lErr
				}
				var admins []domain.User
				for _, u := range all {
					if u.Role == domain.RoleAdmin {
						admins = append(admins, u)
					}
				}
				if len(admins) == 1 {
					targetUser = &admins[0]
				} else {
					return errors.New("multiple admins or no single admin found; specify --user <username>")
				}
			}
			if uErr := uStore.UpdatePassword(ctx, targetUser.ID, hash, false); uErr != nil {
				return uErr
			}
			store.RecordAudit(ctx, "auth", "cli_reset_password", "local_cli", "user", targetUser.ID, "ok", map[string]any{"username": targetUser.Username})
			fmt.Printf("password updated in SQLite and all active sessions revoked for user %q\n", targetUser.Username)
			return nil
		}
	}

	cfg.Auth.PasswordHash = hash
	if cfgPath == "" {
		cfgPath = "akes.yaml"
	}
	if err := config.SavePassword(cfgPath, cfg.Auth.Username, hash); err != nil {
		return err
	}
	fmt.Printf("password hash saved to %s (mode 0600)\n", cfgPath)
	return nil
}

func runCLILogin(cfg *config.Config, targetUsername string, args []string) error {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("usage: akes cli-login --user <username> <codex|claude|opencode|agy|pi|omp>")
	}
	if strings.TrimSpace(targetUsername) == "" {
		return errors.New("--user <username> is required")
	}
	agentName := strings.TrimSpace(args[0])
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	uStore := users.NewStore(store)
	u, err := uStore.GetByUsername(context.Background(), targetUsername)
	if err != nil {
		return fmt.Errorf("user %q not found: %w", targetUsername, err)
	}

	cliHome := agents.CLIHomeForUser(cfg.Storage.DataDir, u.ID)
	for _, sub := range []string{cliHome, filepath.Join(cliHome, ".config"), filepath.Join(cliHome, ".local", "share"), filepath.Join(cliHome, ".cache")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return err
		}
	}

	var bin string
	var cmdArgs []string
	switch agentName {
	case "codex":
		bin, cmdArgs = "codex", []string{"login"}
	case "claude":
		bin, cmdArgs = "claude", []string{"auth", "login"}
	case "opencode", "agy", "pi", "omp":
		bin, cmdArgs = agentName, []string{"login"}
	default:
		return fmt.Errorf("unsupported CLI adapter %q (allowed: codex, claude, opencode, agy, pi, omp)", agentName)
	}
	if _, lookErr := exec.LookPath(bin); lookErr != nil {
		return fmt.Errorf("CLI binary %q not found in PATH", bin)
	}

	cmd := exec.Command(bin, cmdArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TERM=" + os.Getenv("TERM"),
		"LANG=" + os.Getenv("LANG"),
		"HOME=" + cliHome,
		"XDG_CONFIG_HOME=" + filepath.Join(cliHome, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(cliHome, ".local", "share"),
		"XDG_CACHE_HOME=" + filepath.Join(cliHome, ".cache"),
	}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env,
			"USERPROFILE="+cliHome,
			"APPDATA="+filepath.Join(cliHome, "AppData", "Roaming"),
			"LOCALAPPDATA="+filepath.Join(cliHome, "AppData", "Local"),
			"SystemRoot="+os.Getenv("SystemRoot"),
			"COMSPEC="+os.Getenv("COMSPEC"),
		)
	}
	if err := cmd.Run(); err != nil {
		return err
	}
	st := agents.CheckUserCLIAuth(context.Background(), store, cfg.Storage.DataDir, u.ID, agentName, true)
	fmt.Printf("cli-login complete: user=%s agent=%s status=%s cli_home=%s\n", u.Username, agentName, st.AuthStatus, st.CLIHomeDir)
	return nil
}

type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }
func (s *stringListFlag) Set(val string) error {
	val = strings.TrimSpace(val)
	if val != "" {
		*s = append(*s, val)
	}
	return nil
}

func runBridge(args []string) error {
	fs := flag.NewFlagSet("akes bridge", flag.ContinueOnError)
	serverURL := fs.String("server", "", "remote AKES server URL (https://... or loopback http://...)")
	clientName := fs.String("name", "", "human-readable client bridge name")
	enableFSRead := fs.Bool("enable-fs-read", false, "explicitly enable read-only client.fs.* access (default false)")
	enableFSWrite := fs.Bool("enable-fs-write", false, "explicitly enable write client.fs.write access (default false)")
	enableCLIExec := fs.Bool("enable-cli-exec", false, "explicitly enable allowlisted client.cli.exec access (default false)")
	confirmStdioJSON := fs.Bool("confirm-stdio-json", false, "exchange local Confirmation Gate prompts as JSON lines over stdout/stdin (desktop shell mode)")
	var rootPairs stringListFlag
	var allowCmds stringListFlag
	fs.Var(&rootPairs, "root", "allowed local filesystem root as alias=/abs/path (repeatable)")
	fs.Var(&allowCmds, "allow-cmd", "explicit allowed CLI executable name (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	token := strings.TrimSpace(os.Getenv("AKES_BRIDGE_TOKEN"))
	_ = os.Unsetenv("AKES_BRIDGE_TOKEN")
	if token == "" {
		return errors.New("AKES_BRIDGE_TOKEN environment variable is required")
	}

	roots := make(map[string]string, len(rootPairs))
	for _, pair := range rootPairs {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return fmt.Errorf("invalid --root %q (expected alias=/path)", pair)
		}
		roots[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}

	var confirmFn hybrid.ConfirmFunc
	if *confirmStdioJSON {
		dec := json.NewDecoder(os.Stdin)
		confirmFn = func(ctx context.Context, req hybrid.CapabilityRequest) (bool, error) {
			promptID := domain.NewID("cfm")
			promptLine, _ := json.Marshal(map[string]any{
				"event":      "confirm_request",
				"id":         promptID,
				"operation":  req.Operation,
				"root_alias": req.RootAlias,
				"rel_path":   req.RelPath,
				"command":    req.Command,
				"args":       req.Args,
				"cwd_alias":  req.CwdAlias,
				"reason":     req.Reason,
			})
			fmt.Println(string(promptLine))
			type ackMsg struct {
				ID       string `json:"id"`
				Approved bool   `json:"approved"`
			}
			for {
				var ack ackMsg
				if err := dec.Decode(&ack); err != nil {
					return false, err
				}
				if ack.ID == promptID {
					return ack.Approved, nil
				}
			}
		}
	} else {
		confirmFn = func(ctx context.Context, req hybrid.CapabilityRequest) (bool, error) {
			fi, err := os.Stdin.Stat()
			if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
				return false, errors.New("non-interactive bridge requires --confirm-stdio-json (fail closed)")
			}
			fmt.Fprintf(os.Stderr, "\n[AKES Hybrid Confirmation] op=%s root=%s path=%s cmd=%s args=%v reason=%q\nApprove? [y/N]: ",
				req.Operation, req.RootAlias, req.RelPath, req.Command, req.Args, req.Reason)
			reader := bufio.NewReader(os.Stdin)
			ans, err := reader.ReadString('\n')
			if err != nil {
				return false, err
			}
			ans = strings.ToLower(strings.TrimSpace(ans))
			return ans == "y" || ans == "yes", nil
		}
	}

	agent, err := hybrid.NewBridgeAgent(hybrid.AgentConfig{
		ServerURL:       *serverURL,
		BridgeToken:     token,
		ClientName:      *clientName,
		Capabilities:    hybrid.CapabilitySet{FSRead: *enableFSRead, FSWrite: *enableFSWrite, CLIExec: *enableCLIExec},
		Roots:           roots,
		AllowedCommands: allowCmds,
		ConfirmFunc:     confirmFn,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *confirmStdioJSON {
		ready, _ := json.Marshal(map[string]any{"event": "bridge_connecting", "server": *serverURL})
		fmt.Println(string(ready))
	}
	return agent.Run(ctx)
}
