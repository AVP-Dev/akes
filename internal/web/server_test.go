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
}
