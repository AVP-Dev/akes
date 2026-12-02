package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AVP-Dev/akes/internal/buildinfo"
)

func TestSemverCompareAndVersionCheckEndpoint(t *testing.T) {
	if !isNewerSemver("0.4.4", "0.4.3") || !isNewerSemver("v0.4.10", "0.4.3") || !isNewerSemver("1.0.0", "0.9.9") {
		t.Fatal("expected newer semvers to return true")
	}
	if isNewerSemver("0.4.3", "0.4.3") || isNewerSemver("0.4.2", "0.4.3") || isNewerSemver("0.3.99", "0.4.3") {
		t.Fatal("expected equal/older semvers to return false")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9","name":"AKES v9.9.9","html_url":"https://github.com/AVP-Dev/akes/releases/tag/v9.9.9"}`))
	}))
	defer srv.Close()

	a := &Application{}
	a.verCache.apiURL = srv.URL
	a.verCache.client = srv.Client()

	// Cached read before refresh stays read-only and matches current build version.
	rec := httptest.NewRecorder()
	a.handleVersionCheck(rec, httptest.NewRequest(http.MethodGet, "/api/version/check", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var st VersionCheckStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.CurrentVersion != buildinfo.Version || st.UpdateAvailable {
		t.Fatalf("unexpected initial cached status: %+v", st)
	}

	// Explicit ?refresh=1 fetches release metadata cleanly.
	rec2 := httptest.NewRecorder()
	a.handleVersionCheck(rec2, httptest.NewRequest(http.MethodGet, "/api/version/check?refresh=1", nil))
	if err := json.Unmarshal(rec2.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.UpdateAvailable || st.LatestVersion != "9.9.9" || st.ReleaseURL == "" {
		t.Fatalf("expected update_available=true with v9.9.9, got %+v", st)
	}
	_ = context.Background()
}
