package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/web"
	"golang.org/x/sys/unix"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "akes: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	sub := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("akes "+sub, flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "path to akes.yaml")
	forceFlag := false
	includeSecretsFlag := false
	stdinFlag := false
	if sub == "backup" {
		fs.BoolVar(&forceFlag, "force", false, "overwrite destination backup file if it already exists")
		fs.BoolVar(&includeSecretsFlag, "include-secrets", false, "include secret values in backed-up config (discouraged)")
	}
	if sub == "set-password" {
		fs.BoolVar(&stdinFlag, "stdin", false, "read new password from stdin without interactive prompt")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if err := cfg.EnsureStorageDirs(); err != nil {
		return err
	}

	switch sub {
	case "serve":
		return runServe(cfg, *cfgPath)
	case "health":
		return runHealth(cfg)
	case "backup":
		return runBackup(cfg, *cfgPath, fs.Args(), forceFlag, includeSecretsFlag)
	case "restore":
		return runRestore(cfg, *cfgPath, fs.Args(), forceFlag)
	case "doctor":
		return runDoctor(cfg, *cfgPath)
	case "set-password":
		return runSetPassword(cfg, *cfgPath, fs.Args(), stdinFlag, os.Stdin)
	default:
		return fmt.Errorf("unknown command %q (supported: serve, health, backup, restore, doctor, set-password)", sub)
	}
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

func acquireInstanceLock(dataDir string) (*os.File, error) {
	lockPath := filepath.Join(dataDir, "akes.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another AKES instance appears to be running (lock %s held): %w", lockPath, err)
	}
	return f, nil
}

func runServe(cfg *config.Config, cfgPath string) error {
	lockFile, err := acquireInstanceLock(cfg.Storage.DataDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()

	application, err := app.New(cfg, cfgPath)
	if err != nil {
		return err
	}
	defer application.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := application.Start(ctx); err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           application.Web.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		application.Logger.Info(ctx, "AKES server starting",
			"version", web.Version,
			"listen_addr", cfg.Server.ListenAddr,
			"sandbox_detected", string(security.DetectSandbox(cfg.Execution.SandboxMode)),
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		application.Logger.Info(context.Background(), "AKES server shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := httpServer.Shutdown(shutdownCtx)
		application.Close()
		return err
	}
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
	fmt.Printf("ok version=%s db=%s\n", web.Version, cfg.Storage.DBPath)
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
	var st unix.Statfs_t
	if err := unix.Statfs(destDir, &st); err == nil {
		avail := int64(st.Bavail) * int64(st.Bsize)
		if avail > 0 && avail < need {
			return fmt.Errorf("insufficient disk space in %s: available=%d bytes, required>=%d bytes", destDir, avail, need)
		}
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
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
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

	fmt.Printf("AKES Doctor v%s\n", web.Version)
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
	fmt.Printf("  Git: %s\n", strings.TrimSpace(string(gitOut)))
	fmt.Printf("  Available Agents: %v\n", availAgents)
	fmt.Printf("  Storage Usage: %d / %d bytes\n", storage.DirSize(cfg.Storage.DataDir), cfg.Storage.MaxStorageBytes)
	fmt.Printf("  LLM Chat: %s (%s)\n", cfg.LLM.Chat.ModelID, cfg.LLM.Chat.BaseURL)
	fmt.Printf("  ASR Enabled: %v\n", cfg.ASR.Enabled)
	fmt.Printf("  Auth Password Set: %v\n", cfg.Auth.PasswordHash != "")
	return nil
}

func runSetPassword(cfg *config.Config, cfgPath string, args []string, fromStdin bool, stdin io.Reader) error {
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
