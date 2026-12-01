package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func TestCloudflareSettingsVaultAndCatalogRefresh(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	vault, err := security.OpenOrCreateVault(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	redactor := security.NewRedactor()
	cfBudget := decision.NewBudgetTracker(st.DB())

	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/ai/models/search") {
			_, _ = w.Write([]byte(`{"success":true,"result":[{"name":"@cf/cloudflare/clef-flash-v2","description":"Next gen"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":{"answers":{"ok":{"type":"noul","noul":0.95}}}}`))
	}))
	defer catSrv.Close()

	cfProv := decision.NewCloudflareProvider(decision.CloudflareConfig{
		BudgetTracker: cfBudget,
		RedactFunc:    redactor.Redact,
	})
	router := decision.NewRouter(nil, cfProv, decision.ModeLocalOnly, decision.ProviderKindLocal, decision.ProviderKindNone, decision.DefaultRouterTotalBudget)
	app := &Application{
		Store:              st,
		Vault:              vault,
		Redactor:           redactor,
		Decision:           decision.NewService(router, false),
		DecisionRouter:     router,
		CloudflareDecision: cfProv,
		CloudflareBudget:   cfBudget,
	}

	// Save settings with secret token -> encrypted in SQLite, never returned in response.
	body := `{"enabled":true,"account_id":"acc-xyz","api_token":"cf-super-secret-token-999","base_url":"` + catSrv.URL + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/decision/cloudflare/settings", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	app.handleCloudflareDecisionSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings save failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "cf-super-secret-token-999") {
		t.Fatal("API token leaked in settings JSON response")
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["has_token"] != true || got["mode"] != decision.ModeCloudFirst || got["model_id"] != decision.DefaultCloudflareModelID {
		t.Fatalf("unexpected defaults on first enable: %+v", got)
	}
	if !app.Decision.Enabled() {
		t.Fatal("expected Decision service to be enabled live after saving Cloudflare settings")
	}

	// Refresh catalog must not auto-switch active model.
	catReq := httptest.NewRequest(http.MethodPost, "/api/decision/cloudflare/catalog/refresh", bytes.NewBufferString("{}"))
	catRec := httptest.NewRecorder()
	app.handleCloudflareDecisionCatalogRefresh(catRec, catReq)
	if catRec.Code != http.StatusOK {
		t.Fatalf("catalog refresh failed: %d %s", catRec.Code, catRec.Body.String())
	}
	loaded, _, err := loadCloudflareDecisionRecord(context.Background(), st.DB(), vault)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ModelID != decision.DefaultCloudflareModelID {
		t.Fatalf("catalog refresh should not switch active model, got %s", loaded.ModelID)
	}
	if loaded.APIToken != "cf-super-secret-token-999" {
		t.Fatal("expected decrypted token to match saved secret")
	}
}
