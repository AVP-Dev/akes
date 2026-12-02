package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
)

func TestCapabilitiesEndpoint(t *testing.T) {
	t.Run("server mode reports capabilities cleanly", func(t *testing.T) {
		app := newTestApp(t)
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/capabilities", nil)
		rr := httptest.NewRecorder()
		app.Web.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rr.Code)
		}
		var payload map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode JSON: %v", err)
		}
		if payload["mode"] != "server" {
			t.Fatalf("expected mode=server, got %v", payload["mode"])
		}
		if payload["hybrid_supported"] != true {
			t.Fatalf("expected hybrid_supported=true, got %v", payload["hybrid_supported"])
		}
		if payload["desktop_handoff"] != false {
			t.Fatalf("expected desktop_handoff=false in server mode, got %v", payload["desktop_handoff"])
		}
	})

	t.Run("desktop mode arms handoff and redacts handoff token", func(t *testing.T) {
		t.Setenv("AKES_DISABLE_KEYRING", "1")
		tmp := t.TempDir()
		cfg := config.Default()
		cfg.Storage.DataDir = tmp
		cfg.ResolveStoragePaths()
		cfg.Server.RuntimeMode = "desktop"
		cfg.Server.DesktopHandoffToken = strings.Repeat("d3adb33f", 8)
		cfg.Auth.SessionSecret = strings.Repeat("b", 32)
		cfg.LLM.Chat.ModelID = "initial-model"
		cfg.Execution.SandboxMode = "auto"

		app, err := New(cfg, filepath.Join(tmp, "akes.yaml"))
		if err != nil {
			t.Fatalf("app.New desktop failed: %v", err)
		}
		defer app.Close()

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/capabilities", nil)
		rr := httptest.NewRecorder()
		app.Web.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rr.Code)
		}
		var payload map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode JSON: %v", err)
		}
		if payload["mode"] != "desktop" || payload["desktop_handoff"] != true {
			t.Fatalf("unexpected desktop capabilities: %+v", payload)
		}
		// Secret token was cleared from runtime Config after arming Web handler.
		if cfg.Server.DesktopHandoffToken != "" {
			t.Fatal("expected DesktopHandoffToken cleared after Web handoff setup")
		}
	})
}
