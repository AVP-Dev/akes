package tests

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/web"
)

func TestStage1FoundationSmoke(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, err := observability.NewLogger(filepath.Join(dir, "logs", "akes.log"), 1024*1024, 2, security.NewRedactor())
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()

	srv, err := web.NewServer(cfg, filepath.Join(dir, "akes.yaml"), store, logger)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}
}
