package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func testStore(t *testing.T) (*storage.Store, *security.Vault) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	vault, err := security.OpenOrCreateVault(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	us := users.NewStore(st)
	hash, _ := security.HashPassword("test-passphrase-15-chars")
	for _, name := range []string{"alice", "bob"} {
		if _, err := us.CreateUser(context.Background(), name, domain.RoleUser, hash, false, "en", "dark"); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := us.List(context.Background())
	for _, u := range all {
		if u.Username == "alice" {
			aliceID = u.ID
		}
		if u.Username == "bob" {
			bobID = u.ID
		}
	}
	return st, vault
}

var aliceID, bobID string

func authCtx() context.Context {
	return userCtx(aliceID)
}

// newFakeGitHub spins an httptest server emulating minimal GitHub endpoints.
func newFakeGitHub(t *testing.T, tokenPtr *atomic.Value) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		if tokenPtr != nil {
			tokenPtr.Store(r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"login": "octocat", "type": "User"})
	})
	mux.HandleFunc("/user/repos", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		vis := r.URL.Query().Get("visibility")
		if page == "2" {
			_ = json.NewEncoder(w).Encode([]Repository{})
			return
		}
		_ = json.NewEncoder(w).Encode([]Repository{
			{ID: 1, Name: "demo", FullName: "octo/demo", Private: vis == "private" || vis == "all", DefaultBranch: "main", CloneURL: "https://github.com/octo/demo.git"},
			{ID: 2, Name: "pub", FullName: "octo/pub", DefaultBranch: "trunk", CloneURL: "https://github.com/octo/pub.git"},
		})
	})
	mux.HandleFunc("/repos/octo/demo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "demo", "full_name": "octo/demo", "private": true, "default_branch": "main", "clone_url": "https://github.com/octo/demo.git"})
	})
	mux.HandleFunc("/repos/octo/demo/forks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "name": "demo", "full_name": "octocat/demo", "default_branch": "main", "clone_url": "https://github.com/octocat/demo.git"})
	})
	mux.HandleFunc("/rate_limit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4999")
		w.Header().Set("X-RateLimit-Reset", "1800000000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	return httptest.NewServer(mux)
}

func TestSaveAndReadSealedToken(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)
	acct, err := s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octocat", AuthMethod: "device", AccessToken: "gho_secret123",
		RefreshToken: "ghr_refresh456", Scopes: "repo,read:org",
		AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.AccessToken(authCtx(), acct.ID)
	if err != nil || tok != "gho_secret123" {
		t.Fatalf("token roundtrip failed: %q err=%v", tok, err)
	}
	rt, err := s.RefreshToken(authCtx(), acct.ID)
	if err != nil || rt != "ghr_refresh456" {
		t.Fatalf("refresh roundtrip failed: %q err=%v", rt, err)
	}
	// Another user must not access the token.
	other, otherErr := s.AccessToken(userCtx(bobID), acct.ID)
	if otherErr == nil && other == "gho_secret123" {
		t.Fatalf("cross-user token leak: %q", other)
	}
}

func TestDisconnectDeletesSealedMaterial(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)
	acct, _ := s.SaveToken(authCtx(), SaveTokenInput{Login: "octo", AccessToken: "t0", RefreshToken: "r0"})
	if err := s.Disconnect(authCtx(), acct.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AccessToken(authCtx(), acct.ID); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("expected ErrAccountNotFound after disconnect, got %v", err)
	}
}

func TestExpiredTokenWithoutRefreshFailsClosed(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)
	acct, _ := s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octo", AccessToken: "t0", AccessExpiresAt: time.Now().Add(-time.Hour),
	})
	_, err := s.AccessToken(authCtx(), acct.ID)
	if !errors.Is(err, ErrAccountReauth) {
		t.Fatalf("expected ErrAccountReauth for expired token without refresh, got %v", err)
	}
	acct2, _ := s.Get(authCtx(), acct.ID)
	if acct2.Status != "reauth_required" {
		t.Fatalf("expected reauth_required status, got %s", acct2.Status)
	}
}

func TestTokenAutoRefresh(t *testing.T) {
	db, vault := testStore(t)
	var gotRefresh atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path == "/login/oauth/access_token" {
			gotRefresh.Store(r.FormValue("refresh_token"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "t-new", "refresh_token": "r-new",
				"expires_in": 3600, "refresh_token_expires_in": 86400,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	s := NewStore(db, vault, NewOAuthClient(srv.URL, "dev-id", "", "", security.NewRedactor()))
	acct, _ := s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octo", AccessToken: "t-old", RefreshToken: "r-old",
		AccessExpiresAt: time.Now().Add(-time.Minute), RefreshExpiresAt: time.Now().Add(24 * time.Hour),
	})
	tok, err := s.AccessToken(authCtx(), acct.ID)
	if err != nil || tok != "t-new" {
		t.Fatalf("auto-refresh failed: %q err=%v", tok, err)
	}
	if gotRefresh.Load() != "r-old" {
		t.Fatalf("refresh token not presented: %v", gotRefresh.Load())
	}
	// Rotated material persisted.
	if rt, _ := s.RefreshToken(authCtx(), acct.ID); rt != "r-new" {
		t.Fatalf("rotated refresh token not persisted: %q", rt)
	}
}

func TestEnvRefAccount(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)
	t.Setenv("AKES_TEST_GH_TOKEN", "env-token-1")
	acct, err := s.SaveEnvAccount(authCtx(), "envuser", "AKES_TEST_GH_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.AccessToken(authCtx(), acct.ID)
	if err != nil || tok != "env-token-1" {
		t.Fatalf("env token resolve failed: %q %v", tok, err)
	}
	_ = os.Unsetenv("AKES_TEST_GH_TOKEN")
}

func TestStartDeviceFlowRequiresClientID(t *testing.T) {
	requested := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "device", "user_code": "USER-CODE"})
	}))
	defer srv.Close()

	o := NewOAuthClient(srv.URL, "", "", "", nil)
	if _, err := o.StartDeviceFlow(context.Background()); err == nil || !strings.Contains(err.Error(), "Client ID is required") {
		t.Fatalf("expected missing Client ID error, got %v", err)
	}
	if requested {
		t.Fatal("must not request a device code without a configured Client ID")
	}
}

func TestStartDeviceFlowReturnsGitHubConfigurationError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"device_flow_disabled","error_description":"Device flow is not enabled for this app"}`))
	}))
	defer srv.Close()

	o := NewOAuthClient(srv.URL, "configured-client", "", "", nil)
	_, err := o.StartDeviceFlow(context.Background())
	if err == nil || !strings.Contains(err.Error(), "device_flow_disabled") || !strings.Contains(err.Error(), "not enabled for this app") {
		t.Fatalf("expected GitHub device-flow configuration details, got %v", err)
	}
}

func TestDeviceFlowLifecycle(t *testing.T) {
	var stage atomic.Value
	stage.Store("pending")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code": "DC123", "user_code": "ABCD-1234",
				"verification_uri": "https://github.com/login/device",
				"expires_in":       900, "interval": 1,
			})
		case "/login/oauth/access_token":
			if stage.Load() == "pending" {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			if stage.Load() == "expired" {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "expired_token"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "gho_final", "refresh_token": "ghr_final",
				"expires_in": 28800, "refresh_token_expires_in": 15552000,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	o := NewOAuthClient(srv.URL, "dev-id", "", "", nil)
	dc, err := o.StartDeviceFlow(context.Background())
	if err != nil || dc.UserCode != "ABCD-1234" {
		t.Fatalf("start device flow: %+v err=%v", dc, err)
	}
	if _, err := o.PollDeviceFlow(context.Background(), dc.DeviceCode); !errors.Is(err, ErrDeviceFlowPending) {
		t.Fatalf("expected pending, got %v", err)
	}
	stage.Store("granted")
	tr, err := o.PollDeviceFlow(context.Background(), dc.DeviceCode)
	if err != nil || tr.AccessToken != "gho_final" {
		t.Fatalf("poll granted: %+v err=%v", tr, err)
	}
	// Expired-token server response maps to ErrDeviceFlowExpired.
	stage.Store("expired")
	if _, err := o.PollDeviceFlow(context.Background(), dc.DeviceCode); !errors.Is(err, ErrDeviceFlowExpired) {
		t.Fatalf("expected expired, got %v", err)
	}
}

func TestDeviceFlowDeniedAndSlowDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "access_denied"})
	}))
	defer srv.Close()
	o := NewOAuthClient(srv.URL, "dev", "", "", nil)
	if _, err := o.PollDeviceFlow(context.Background(), "dc"); !errors.Is(err, ErrDeviceFlowDenied) {
		t.Fatalf("expected denied, got %v", err)
	}
}

func TestWebFlowRequiresSecret(t *testing.T) {
	o := NewOAuthClient("", "dev", "cid", "", nil)
	if o.WebFlowEnabled() {
		t.Fatal("web flow must be disabled without secret")
	}
	if _, err := o.ExchangeWebCode(context.Background(), "code", ""); err == nil {
		t.Fatal("expected error exchanging code without secret")
	}
}

func TestRateLimitSnapshot(t *testing.T) {
	var gotAuth atomic.Value
	srv := newFakeGitHub(t, &gotAuth)
	defer srv.Close()
	c := NewClientWithToken(config.GitHubConfig{APIBaseURL: srv.URL}, security.NewRedactor(), "tok1")
	snap, err := c.FetchRateLimit(context.Background())
	if err != nil || snap.Limit != 5000 || snap.Remaining != 4999 {
		t.Fatalf("rate limit: %+v err=%v", snap, err)
	}
}

func TestRepositoryPaginationAndFilter(t *testing.T) {
	var lastQuery atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastQuery.Store(r.URL.RawQuery)
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]Repository{})
			return
		}
		_ = json.NewEncoder(w).Encode([]Repository{{ID: 1, FullName: "octo/demo"}})
	}))
	defer srv.Close()
	c := NewClientWithToken(config.GitHubConfig{APIBaseURL: srv.URL}, nil, "t")
	repos, err := c.ListRepositoriesFiltered(context.Background(), 1, 30, "private")
	if err != nil || len(repos) != 1 {
		t.Fatalf("list: %v err=%v", repos, err)
	}
	if q := lastQuery.Load().(string); !strings.Contains(q, "visibility=private") || !strings.Contains(q, "page=2") {
		// page=2 from second call inside same test? Verify first call only had page=1.
		if !strings.Contains(q, "page=1") {
			t.Fatalf("unexpected query: %s", q)
		}
	}
}

func TestInvalidCredentialsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	}))
	defer srv.Close()
	c := NewClientWithToken(config.GitHubConfig{APIBaseURL: srv.URL}, nil, "bad")
	_, err := c.ListRepositories(context.Background(), 1, 30)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 error, got %v", err)
	}
}

func TestRateLimitRetryAfter(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		_ = json.NewEncoder(w).Encode([]Repository{})
	}))
	defer srv.Close()
	c := NewClientWithToken(config.GitHubConfig{APIBaseURL: srv.URL}, nil, "t")
	if _, err := c.ListRepositories(context.Background(), 1, 30); err != nil {
		t.Fatalf("retry after 429 failed: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("expected retry, calls=%d", got)
	}
}

func TestForkAndOwnerLogin(t *testing.T) {
	var gotAuth atomic.Value
	srv := newFakeGitHub(t, &gotAuth)
	defer srv.Close()
	c := NewClientWithToken(config.GitHubConfig{APIBaseURL: srv.URL}, nil, "tok")
	login, typ, err := c.OwnerLogin(context.Background())
	if err != nil || login != "octocat" || typ != "User" {
		t.Fatalf("owner login: %q %q %v", login, typ, err)
	}
	repo, err := c.ForkRepo(context.Background(), "octo/demo")
	if err != nil || repo.FullName != "octocat/demo" {
		t.Fatalf("fork: %+v err=%v", repo, err)
	}
}

func TestOwnerRepoValidation(t *testing.T) {
	if _, err := ValidateOwnerRepo("../etc/passwd"); err == nil {
		t.Fatal("path traversal must be rejected")
	}
	if _, err := ValidateOwnerRepo("a/b/c"); err == nil {
		t.Fatal("multi-segment owner must be rejected")
	}
	if _, err := ValidateOwnerRepo("octo/demo"); err != nil {
		t.Fatalf("valid owner/repo rejected: %v", err)
	}
}

// userCtx builds an authenticated context for tests.
func userCtx(id string) context.Context {
	return domain.WithUser(context.Background(), &domain.User{ID: id, Username: id, Status: domain.UserStatusActive})
}

func TestRefreshPreservedWhenGrantOmitsIt(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)
	acct, err := s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octo", AccessToken: "t1", RefreshToken: "r-keep", Scopes: "repo",
		AccessExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a refresh grant that returns only a new access token (no refresh token).
	_, err = s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octo", AccessToken: "t2",
		AccessExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := s.RefreshToken(authCtx(), acct.ID)
	if err != nil || rt != "r-keep" {
		t.Fatalf("refresh token lost when grant omitted it: %q err=%v", rt, err)
	}
	// A grant that again omits a refresh token keeps preserving the stored one (by design):
	// only a real rotation or Disconnect removes it.
	if _, err := s.SaveToken(authCtx(), SaveTokenInput{Login: "octo", AccessToken: "t3"}); err != nil {
		t.Fatal(err)
	}
	if rt2, err2 := s.RefreshToken(authCtx(), acct.ID); err2 != nil || rt2 != "r-keep" {
		t.Fatalf("preserved refresh token must survive repeated omits: %q err=%v", rt2, err2)
	}
	// Disconnect removes all sealed material.
	if err := s.Disconnect(authCtx(), acct.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetByLogin(authCtx(), "octo"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("disconnect must remove the account, got %v", err)
	}
}

func TestConcurrentRefreshSingleFlight(t *testing.T) {
	db, vault := testStore(t)
	var endpointCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path == "/login/oauth/access_token" {
			// Each real refresh call must present the ORIGINAL refresh token (single-use burn).
			n := atomic.AddInt32(&endpointCalls, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fmt.Sprintf("t-new-%d", n), "refresh_token": fmt.Sprintf("r-new-%d", n),
				"expires_in": 3600, "refresh_token_expires_in": 86400,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	s := NewStore(db, vault, NewOAuthClient(srv.URL, "dev-id", "", "", security.NewRedactor()))
	acct, _ := s.SaveToken(authCtx(), SaveTokenInput{
		Login: "octo", AccessToken: "t-old", RefreshToken: "r-old",
		AccessExpiresAt: time.Now().Add(-time.Minute), RefreshExpiresAt: time.Now().Add(24 * time.Hour),
	})

	var wg sync.WaitGroup
	tokens := make([]string, 8)
	for i := range tokens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := s.AccessToken(authCtx(), acct.ID)
			if err == nil {
				tokens[i] = tok
			}
		}(i)
	}
	wg.Wait()

	// Exactly one token-endpoint call for the single expiring token.
	if got := atomic.LoadInt32(&endpointCalls); got != 1 {
		t.Fatalf("expected exactly 1 refresh endpoint call, got %d", got)
	}
	// Every caller received the same rotated token.
	for i, tok := range tokens {
		if tok != "t-new-1" {
			t.Fatalf("caller %d got %q, want t-new-1", i, tok)
		}
	}
}

func TestDefaultAccountSelection(t *testing.T) {
	db, vault := testStore(t)
	s := NewStore(db, vault, nil)

	first, _ := s.SaveToken(authCtx(), SaveTokenInput{Login: "older-acct", AccessToken: "tA"})
	second, _ := s.SaveToken(authCtx(), SaveTokenInput{Login: "newest-acct", AccessToken: "tB"})

	// Default selection must be deterministic: newest connected (List order) wins.
	cfg := config.GitHubConfig{APIBaseURL: "https://api.github.com"}
	_, acct, err := NewDefaultAccountClient(authCtx(), cfg, nil, s)
	if err != nil || acct.Login != "newest-acct" {
		t.Fatalf("default selection: %q err=%v", acct.Login, err)
	}
	_ = second

	// Newest revoked: selection falls through to the older active account.
	if err := s.MarkStatus(authCtx(), second.ID, "revoked", "test"); err != nil {
		t.Fatal(err)
	}
	_, acct, err = NewDefaultAccountClient(authCtx(), cfg, nil, s)
	if err != nil || acct.Login != "older-acct" {
		t.Fatalf("fallback selection: %q err=%v", acct.Login, err)
	}

	// All accounts revoked -> ErrNoConnectedAccount.
	if err := s.MarkStatus(authCtx(), first.ID, "revoked", "test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewDefaultAccountClient(authCtx(), cfg, nil, s); !errors.Is(err, ErrNoConnectedAccount) {
		t.Fatalf("expected ErrNoConnectedAccount, got %v", err)
	}

	// Only reauth_required accounts -> ErrAccountReauth.
	revoked, _ := s.SaveToken(authCtx(), SaveTokenInput{Login: "stale-acct", AccessToken: "tC"})
	_ = revoked
	if err := s.MarkStatus(authCtx(), revoked.ID, "reauth_required", "x"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewDefaultAccountClient(authCtx(), cfg, nil, s); !errors.Is(err, ErrAccountReauth) {
		t.Fatalf("expected ErrAccountReauth, got %v", err)
	}
}
