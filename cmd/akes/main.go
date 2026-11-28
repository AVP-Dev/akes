package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/web"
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
		return runBackup(cfg, fs.Args())
	case "restore":
		return runRestore(cfg, fs.Args())
	case "doctor":
		return runDoctor(cfg)
	case "set-password":
		return runSetPassword(cfg, *cfgPath, fs.Args())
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

func runServe(cfg *config.Config, cfgPath string) error {
	redactor := security.NewRedactor(cfg.KnownSecrets()...)
	logger, err := observability.NewLogger(
		filepath.Join(cfg.Storage.LogsDir, "akes.log"),
		cfg.Storage.LogMaxBytes,
		cfg.Storage.LogKeepFiles,
		redactor,
	)
	if err != nil {
		return err
	}
	defer logger.Close()

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()

	srv, err := web.NewServer(cfg, cfgPath, store, logger)
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info(ctx, "AKES server starting",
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
		logger.Info(context.Background(), "AKES server shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return store.CheckpointWAL(context.Background())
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

func runBackup(cfg *config.Config, args []string) error {
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	dest := filepath.Join(cfg.Storage.BackupsDir, fmt.Sprintf("akes-backup-%s.db", time.Now().UTC().Format("20060102-150405")))
	if len(args) > 0 && args[0] != "" {
		dest = args[0]
	}
	if err := store.BackupSnapshot(context.Background(), dest); err != nil {
		return err
	}
	fmt.Printf("backup created: %s\n", dest)
	return nil
}

func runRestore(cfg *config.Config, args []string) error {
	if len(args) < 1 || args[0] == "" {
		return errors.New("usage: akes restore <backup-db-path>")
	}
	src := args[0]
	// Validate backup snapshot integrity before replacing target DB
	checkStore, err := storage.Open(src)
	if err != nil {
		return fmt.Errorf("invalid backup db: %w", err)
	}
	if err := checkStore.IntegrityCheck(context.Background()); err != nil {
		_ = checkStore.Close()
		return fmt.Errorf("backup integrity check failed: %w", err)
	}
	_ = checkStore.Close()

	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	_ = os.Remove(cfg.Storage.DBPath + "-wal")
	_ = os.Remove(cfg.Storage.DBPath + "-shm")
	tmp := cfg.Storage.DBPath + ".restore.tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, cfg.Storage.DBPath); err != nil {
		return err
	}
	fmt.Printf("restored database from %s to %s\n", src, cfg.Storage.DBPath)
	return nil
}

func runDoctor(cfg *config.Config) error {
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.IntegrityCheck(context.Background()); err != nil {
		return err
	}
	sb := security.DetectSandbox(cfg.Execution.SandboxMode)
	fmt.Printf("AKES Doctor v%s\n", web.Version)
	fmt.Printf("  DB: ok (%s)\n", cfg.Storage.DBPath)
	fmt.Printf("  Sandbox: %q (allow_unisolated=%v)\n", sb, cfg.Execution.AllowUnisolated)
	fmt.Printf("  LLM Chat: %s (%s)\n", cfg.LLM.Chat.ModelID, cfg.LLM.Chat.BaseURL)
	fmt.Printf("  ASR Enabled: %v\n", cfg.ASR.Enabled)
	fmt.Printf("  Auth Password Set: %v\n", cfg.Auth.PasswordHash != "")
	return nil
}

func runSetPassword(cfg *config.Config, cfgPath string, args []string) error {
	if len(args) < 1 || args[0] == "" {
		return errors.New("usage: akes set-password <new-password>")
	}
	hash, err := security.HashPassword(args[0])
	if err != nil {
		return err
	}
	cfg.Auth.PasswordHash = hash
	if cfgPath == "" {
		cfgPath = "akes.yaml"
	}
	if err := cfg.Save(cfgPath); err != nil {
		return err
	}
	fmt.Printf("password hash saved to %s\n", cfgPath)
	return nil
}
