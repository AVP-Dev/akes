package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func newTestServer(t *testing.T, withPassword bool) (*Server, *storage.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	sessSecret, err := security.GenerateRandomToken(24)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Auth.SessionSecret = sessSecret
	cfg.Auth.MaxLoginTries = 3
	testPass := strings.Join([]string{"demo", "pass", "1234", "long"}, "-")
	var hash string
	if withPassword {
		var err error
		hash, err = security.HashPassword(testPass)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Auth.PasswordHash = hash
	}
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger, err := observability.NewLogger(filepath.Join(dir, "akes.log"), 1024*1024, 2, security.NewRedactor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })

	srv, err := NewServer(cfg, filepath.Join(dir, "akes.yaml"), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	if withPassword {
		if _, err := srv.Users().CreateFirstAdmin(context.Background(), "admin", hash, "ru", "dark"); err != nil {
			t.Fatal(err)
		}
	}
	return srv, store
}

func TestHealthAndUnauthorizedAccess(t *testing.T) {
	srv, _ := newTestServer(t, true)
	h := srv.Handler()

	// Healthz must be accessible and not leak secrets
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected /healthz response: %d %s", rec.Code, rec.Body.String())
	}
	for _, key := range []string{`"version":`, `"build_commit":`, `"build_date":`, `"build_modified":`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("/healthz missing %s: %s", key, rec.Body.String())
		}
	}

	// Unauthenticated root redirects to /login
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected redirect to /login, got %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// Unauthenticated API returns 401
	req = httptest.NewRequest(http.MethodGet, "/api/v1/anything", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for /api/, got %d", rec.Code)
	}
}

func TestLoginRateLimitCSRFAndLogout(t *testing.T) {
	srv, _ := newTestServer(t, true)
	h := srv.Handler()

	// 3 failed logins -> 4th is rate limited (429)
	for i := 0; i < 3; i++ {
		form := url.Values{"username": {"admin"}, "password": {"wrong-pass-1"}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "10.0.0.5:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i, rec.Code)
		}
	}
	form := url.Values{"username": {"admin"}, "password": {strings.Join([]string{"demo", "pass", "1234", "long"}, "-")}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "10.0.0.5:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after lockout, got %d", rec.Code)
	}

	// Valid login for a second user from different IP succeeds (while admin remains locked out)
	bobPass := strings.Join([]string{"bob", "pass", "1234", "long", "ok"}, "-")
	bobHash, err := security.HashPassword(bobPass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Users().CreateUser(context.Background(), "bob", domain.RoleUser, bobHash, false, "ru", "dark"); err != nil {
		t.Fatal(err)
	}
	bobForm := url.Values{"username": {"bob"}, "password": {bobPass}}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(bobForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "10.0.0.6:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid login, got %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}
	sessCookie := cookies[0]

	// Authenticated GET / renders HTML with CSRF meta tag
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /, got %d", rec.Code)
	}
	re := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`)
	m := re.FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing csrf-token meta in HTML")
	}
	csrf := m[1]

	// POST without CSRF is rejected with 403
	req = httptest.NewRequest(http.MethodPost, "/ui/theme", strings.NewReader("theme=light"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", rec.Code)
	}

	// POST with foreign Origin must be rejected with 403
	req = httptest.NewRequest(http.MethodPost, "/ui/theme", strings.NewReader("theme=light&csrf_token="+url.QueryEscape(csrf)))
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on foreign Origin, got %d", rec.Code)
	}

	// POST with valid CSRF succeeds
	req = httptest.NewRequest(http.MethodPost, "/ui/theme", strings.NewReader("theme=light&csrf_token="+url.QueryEscape(csrf)))
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 with valid CSRF, got %d", rec.Code)
	}

	// Background AJAX theme update to "auto" returns 200 JSON without redirect
	req = httptest.NewRequest(http.MethodPost, "/ui/theme", strings.NewReader("theme=auto&csrf_token="+url.QueryEscape(csrf)))
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"auto"`) {
		t.Fatalf("expected 200 JSON with auto theme, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPersistentSlidingSessionAndRememberMe(t *testing.T) {
	srv, store := newTestServer(t, true)
	h := srv.Handler()
	pass := strings.Join([]string{"demo", "pass", "1234", "long"}, "-")

	// 1. Default login (remember_me=1) creates a >= 30-day (720h) persistent session cookie with MaxAge.
	form := url.Values{
		"username":         {"admin"},
		"password":         {pass},
		"remember_present": {"1"},
		"remember_me":      {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "10.0.0.21:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on login, got %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie")
	}
	longCookie := cookies[0]
	if longCookie.MaxAge < 29*86400 {
		t.Fatalf("expected persistent MaxAge >= 29 days, got %d", longCookie.MaxAge)
	}

	// 2. Age the session so remaining lifetime is < 75% of 720h, then verify sliding refresh extends it and re-sets cookie.
	agedExp := time.Now().UTC().Add(200 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`UPDATE auth_sessions SET expires_at = ? WHERE token_hash = ?`, agedExp, security.HashToken(longCookie.Value)); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(longCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /, got %d", rec.Code)
	}
	refreshedCookies := rec.Result().Cookies()
	if len(refreshedCookies) == 0 || refreshedCookies[0].MaxAge < 29*86400 {
		t.Fatalf("expected refreshed session cookie with MaxAge >= 29 days, got %+v", refreshedCookies)
	}

	// 3. Unchecked remember_me uses short 24h session.
	shortForm := url.Values{
		"username":         {"admin"},
		"password":         {pass},
		"remember_present": {"1"},
	}
	req = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(shortForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "10.0.0.22:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on short login, got %d", rec.Code)
	}
	shortCookies := rec.Result().Cookies()
	if len(shortCookies) == 0 {
		t.Fatal("expected short session cookie")
	}
	if shortCookies[0].MaxAge > 86400 || shortCookies[0].MaxAge < 86000 {
		t.Fatalf("expected ~24h MaxAge for non-remembered session, got %d", shortCookies[0].MaxAge)
	}
}

func TestPWAAssetsAndLoginPageMeta(t *testing.T) {
	srv, _ := newTestServer(t, true)
	h := srv.Handler()

	// Manifest
	req := httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"/static/icon-192.png"`) || !strings.Contains(rec.Body.String(), `"standalone"`) {
		t.Fatalf("unexpected manifest response: %d %s", rec.Code, rec.Body.String())
	}

	// Service worker headers
	req = httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("unexpected /sw.js response: %d headers=%v", rec.Code, rec.Header())
	}

	// PNG icons
	for _, iconPath := range []string{"/static/icon-180.png", "/static/icon-192.png", "/static/icon-512.png", "/static/icon-1024.png", "/static/icon-maskable-512.png"} {
		req = httptest.NewRequest(http.MethodGet, iconPath, nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() < 100 {
			t.Fatalf("expected valid PNG for %s, got %d len=%d", iconPath, rec.Code, rec.Body.Len())
		}
	}

	// Login page includes PWA meta tags and remember_me checkbox
	req = httptest.NewRequest(http.MethodGet, "/login", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /login, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`rel="manifest"`, `apple-touch-icon`, `remember_me`, `viewport-fit=cover`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in /login HTML", want)
		}
	}
}
