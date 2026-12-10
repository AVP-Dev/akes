package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
)

func TestVersionCheckHTTPRouteIsAuthenticatedAndRegistered(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := app.Web.Sessions().Create(context.Background(), u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/version/check", nil)
	req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
	rec := httptest.NewRecorder()
	app.Web.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/version/check returned %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var status VersionCheckStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode version check response: %v", err)
	}
	if status.CurrentVersion != buildinfo.Version {
		t.Fatalf("version check reported current=%q, want %q", status.CurrentVersion, buildinfo.Version)
	}
}

func TestSemverCompareAndVersionCheckEndpoint(t *testing.T) {
	if !isNewerSemver("0.4.4", "0.4.3") || !isNewerSemver("v0.4.10", "0.4.3") || !isNewerSemver("1.0.0", "0.9.9") {
		t.Fatal("expected newer semvers to return true")
	}
	if isNewerSemver("0.4.3", "0.4.3") || isNewerSemver("0.4.2", "0.4.3") || isNewerSemver("0.3.99", "0.4.3") {
		t.Fatal("expected equal/older semvers to return false")
	}

	assetName := expectedReleaseAssetName()
	newBin := []byte("#!/bin/sh\necho akes-9.9.9\n")
	sum := sha256.Sum256(newBin)
	sumHex := hex.EncodeToString(sum[:])
	sumsBody := fmt.Sprintf("%s  %s\n", sumHex, assetName)

	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"tag_name":"v9.9.9",
				"name":"AKES v9.9.9",
				"html_url":"https://github.com/AVP-Dev/akes/releases/tag/v9.9.9",
				"assets":[
					{"name":"%s","browser_download_url":"%s/dl/%s"},
					{"name":"SHA256SUMS.txt","browser_download_url":"%s/dl/SHA256SUMS.txt"}
				]
			}`, assetName, baseURL, assetName, baseURL)
		case "/dl/" + assetName:
			_, _ = w.Write(newBin)
		case "/dl/SHA256SUMS.txt":
			_, _ = w.Write([]byte(sumsBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	dir := t.TempDir()
	binPath := filepath.Join(dir, "akes")
	origBin := []byte("original-binary-payload")
	if err := os.WriteFile(binPath, origBin, 0o755); err != nil {
		t.Fatal(err)
	}

	a := &Application{}
	a.verCache.apiURL = srv.URL + "/latest"
	a.verCache.client = srv.Client()
	a.verCache.execPathFn = func() (string, error) { return binPath, nil }

	var restartedPath string
	restartedCh := make(chan string, 1)
	a.SetRestartHook(func(p string) {
		restartedCh <- p
	})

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

	// Explicit ?refresh=1 fetches release metadata cleanly and detects self-update capability.
	rec2 := httptest.NewRecorder()
	a.handleVersionCheck(rec2, httptest.NewRequest(http.MethodGet, "/api/version/check?refresh=1", nil))
	if err := json.Unmarshal(rec2.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.UpdateAvailable || st.LatestVersion != "9.9.9" || st.ReleaseURL == "" || !st.CanSelfUpdate || !st.ChecksumAvailable {
		t.Fatalf("expected update_available & can_self_update=true with v9.9.9, got %+v", st)
	}

	// Mismatched SHA-256 fails closed without modifying the binary on disk.
	sumsBody = fmt.Sprintf("0000000000000000000000000000000000000000000000000000000000000000  %s\n", assetName)
	badRec := httptest.NewRecorder()
	a.handleVersionUpdate(badRec, httptest.NewRequest(http.MethodPost, "/api/version/update", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on SHA mismatch, got %d (%s)", badRec.Code, badRec.Body.String())
	}
	gotAfterBad, err := os.ReadFile(binPath)
	if err != nil || string(gotAfterBad) != string(origBin) {
		t.Fatalf("binary must remain untouched on checksum mismatch")
	}

	sumsBody = fmt.Sprintf("%s  %s\n", sumHex, assetName)
	rollbackPath := binPath + ".rollback-pre-v" + buildinfo.Version
	if err := os.Mkdir(rollbackPath, 0o700); err != nil {
		t.Fatal(err)
	}
	noRollback := httptest.NewRecorder()
	a.handleVersionUpdate(noRollback, httptest.NewRequest(http.MethodPost, "/api/version/update", nil))
	if noRollback.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when rollback cannot be saved, got %d (%s)", noRollback.Code, noRollback.Body.String())
	}
	unchanged, err := os.ReadFile(binPath)
	if err != nil || string(unchanged) != string(origBin) {
		t.Fatalf("expected original binary after rollback failure, got %q (err=%v)", unchanged, err)
	}
	if err := os.Remove(rollbackPath); err != nil {
		t.Fatal(err)
	}

	// Valid SHA-256 downloads, verifies, saves rollback, swaps binary atomically, and schedules restart.
	okRec := httptest.NewRecorder()
	a.handleVersionUpdate(okRec, httptest.NewRequest(http.MethodPost, "/api/version/update", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on self-update, got %d (%s)", okRec.Code, okRec.Body.String())
	}
	gotNew, err := os.ReadFile(binPath)
	if err != nil || string(gotNew) != string(newBin) {
		t.Fatalf("expected binary replaced with v9.9.9 payload, got %q (err=%v)", string(gotNew), err)
	}
	rollbackBytes, err := os.ReadFile(rollbackPath)
	if err != nil || string(rollbackBytes) != string(origBin) {
		t.Fatalf("expected rollback backup of original binary")
	}
	wantRestartPath, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		wantRestartPath = binPath
	}
	restartedPath = <-restartedCh
	if restartedPath != wantRestartPath {
		t.Fatalf("expected restart hook called with %s, got %s", wantRestartPath, restartedPath)
	}
}

func TestEnablingAutoUpdateImmediatelyChecksAvailableRelease(t *testing.T) {
	a := newTestApp(t)
	assetName := expectedReleaseAssetName()
	newBin := []byte("updated-binary")
	sum := sha256.Sum256(newBin)
	sumHex := hex.EncodeToString(sum[:])
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v9.9.9", "name": "AKES v9.9.9", "html_url": srv.URL + "/release",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": srv.URL + "/binary"},
					{"name": "SHA256SUMS.txt", "browser_download_url": srv.URL + "/sums"},
				},
			})
		case "/sums":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
		case "/binary":
			_, _ = w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	binPath := filepath.Join(t.TempDir(), "akes")
	if err := os.WriteFile(binPath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.verCache.apiURL = srv.URL + "/latest"
	a.verCache.client = srv.Client()
	a.verCache.downloadClient = srv.Client()
	a.verCache.execPathFn = func() (string, error) { return binPath, nil }
	restarted := make(chan string, 1)
	a.SetRestartHook(func(p string) { restarted <- p })

	req := httptest.NewRequest(http.MethodPost, "/api/version/auto-update", strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.handleSetAutoUpdate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable auto-update: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		AutoUpdate   bool `json:"auto_update"`
		CheckStarted bool `json:"check_started"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || !response.AutoUpdate || !response.CheckStarted {
		t.Fatalf("expected enabled preference and immediate check signal, response=%+v err=%v", response, err)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		progress := a.getUpdateProgress()
		t.Fatalf("enabling auto-update should immediately check and install an available release; progress=%+v", progress)
	}
	got, err := os.ReadFile(binPath)
	if err != nil || string(got) != string(newBin) {
		t.Fatalf("expected background update on enable, got %q err=%v", got, err)
	}
}

func TestAutoUpdateSettingAndBackgroundExecution(t *testing.T) {
	a := newTestApp(t)
	// This test separately exercises preference persistence and a manually driven
	// background update; the immediate-on-enable behavior has its own integration test.
	// Keep the app background worker disabled while this fixture replaces version-cache dependencies.
	a.bgCtx = nil
	if !a.isAutoUpdateEnabled(context.Background()) {
		t.Fatal("expected server auto_update enabled by default")
	}

	disableReq := httptest.NewRequest(http.MethodPost, "/api/version/auto-update", strings.NewReader(`{"enabled":false}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableRec := httptest.NewRecorder()
	a.handleSetAutoUpdate(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("expected 200 disabling auto-update, got %d (%s)", disableRec.Code, disableRec.Body.String())
	}
	if a.isAutoUpdateEnabled(context.Background()) {
		t.Fatal("expected auto_update persisted as false after explicit opt-out")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/version/auto-update", strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.handleSetAutoUpdate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling auto-update, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !a.isAutoUpdateEnabled(context.Background()) {
		t.Fatal("expected auto_update persisted as true")
	}

	// Desktop .app bundles delegate updates to AKES Desktop and must disable sidecar self-overwrite.
	prevMode := a.Config.Server.RuntimeMode
	a.Config.Server.RuntimeMode = "desktop"
	desktopSt := a.getVersionStatus()
	if desktopSt.InstallKind != "desktop_bundle" || desktopSt.CanSelfUpdate || desktopSt.AutoUpdate {
		t.Fatalf("expected desktop_bundle mode to disable server self-update, got %+v", desktopSt)
	}
	a.Config.Server.RuntimeMode = prevMode

	assetName := expectedReleaseAssetName()
	newBin := []byte("#!/bin/sh\necho akes-bg-9.9.9\n")
	sum := sha256.Sum256(newBin)
	sumHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v9.9.9",
				"name":     "AKES v9.9.9",
				"html_url": srv.URL + "/releases/v9.9.9",
				"assets": []map[string]any{
					{"name": assetName, "browser_download_url": srv.URL + "/bin/" + assetName},
					{"name": "SHA256SUMS.txt", "browser_download_url": srv.URL + "/SHA256SUMS.txt"},
				},
			})
		case "/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
		case "/bin/" + assetName:
			_, _ = w.Write(newBin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binPath := filepath.Join(t.TempDir(), "akes")
	if err := os.WriteFile(binPath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.verCache.apiURL = srv.URL + "/latest"
	a.verCache.client = srv.Client()
	a.verCache.execPathFn = func() (string, error) { return binPath, nil }
	restartedCh := make(chan string, 1)
	a.SetRestartHook(func(p string) { restartedCh <- p })

	st := a.refreshVersionStatus(context.Background())
	if !st.AutoUpdate || !st.UpdateAvailable {
		t.Fatalf("expected auto_update and update_available true, got %+v", st)
	}
	a.maybeAutoUpdate(context.Background(), st)
	<-restartedCh

	gotBin, err := os.ReadFile(binPath)
	if err != nil || string(gotBin) != string(newBin) {
		t.Fatalf("expected background auto-update to replace binary, got %q (err=%v)", string(gotBin), err)
	}
	stAfter := a.getVersionStatus()
	if stAfter.UpdateProgress == nil || stAfter.UpdateProgress.Stage != "restarting" || !stAfter.UpdateProgress.AutoUpdate {
		t.Fatalf("expected restarting auto_update progress, got %+v", stAfter.UpdateProgress)
	}
}
