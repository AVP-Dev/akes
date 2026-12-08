package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/web"
)

// ghTestApp returns an app with an authenticated admin session cookie and CSRF token.
func ghTestApp(t *testing.T) (*Application, *http.Cookie, string) {
	t.Helper()
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := app.Web.Sessions().Create(context.Background(), u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return app, &http.Cookie{Name: "akes_session", Value: sess.Token}, sess.CSRFToken
}

func ghJSON(t *testing.T, app *Application, cookie *http.Cookie, csrf string, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	app.Web.Handler().ServeHTTP(rr, req)
	return rr
}

func TestGitHubStatusRequiresAuth(t *testing.T) {
	app, _, _ := ghTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/github/status", nil)
	rr := httptest.NewRecorder()
	app.Web.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized && rr.Code != http.StatusSeeOther {
		t.Fatalf("expected 401/303 without session, got %d", rr.Code)
	}
}

func TestGitHubStatusUnauthenticatedNoAccounts(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	rr := ghJSON(t, app, cookie, csrf, http.MethodGet, "/api/github/status", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status: %d %s", rr.Code, rr.Body.String())
	}
	var view ghStatusView
	if err := json.Unmarshal(rr.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Connected {
		t.Fatal("no accounts expected")
	}
	if strings.Contains(rr.Body.String(), "nonce") || strings.Contains(rr.Body.String(), "ciphertext") {
		t.Fatalf("sealed material leaked in status response: %s", rr.Body.String())
	}
}

func TestCloneEndpointRequiresAuthAndValidatesRepo(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	rr := ghJSON(t, app, cookie, csrf, http.MethodPost, "/api/projects/clone", map[string]any{"owner_repo": "../etc/passwd"})
	if rr.Code == http.StatusOK {
		t.Fatalf("path traversal owner_repo must not succeed: %d", rr.Code)
	}
}

func TestProjectEndpointsReturn404ForUnknownProject(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/projects/proj_none/status"},
		{http.MethodGet, "/api/projects/proj_none/branches"},
		{http.MethodGet, "/api/projects/proj_none/worktrees"},
		{http.MethodPost, "/api/projects/proj_none/pull"},
		{http.MethodPost, "/api/projects/proj_none/push"},
	} {
		rr := ghJSON(t, app, cookie, csrf, tc.method, tc.path, nil)
		if rr.Code == http.StatusOK {
			t.Fatalf("%s %s must not succeed for unknown project", tc.method, tc.path)
		}
	}
}

func TestLaunchAgentRejectsUnknownAgent(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	u, _ := app.Users.List(context.Background())
	first := u[0]
	ctx := domain.WithUser(context.Background(), &first)
	if _, err := app.Projects.Register(ctx, registerInputForTest()); err != nil {
		t.Fatalf("register project: %v", err)
	}
	projs, _ := app.Projects.List(ctx, "")
	pid := projs[0].ID
	rr := ghJSON(t, app, cookie, csrf, http.MethodPost, "/api/projects/"+pid+"/launch", map[string]any{
		"agent": "no-such-agent", "title": "t", "description": "d",
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown agent must be rejected, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestLaunchAgentCreatesAwaitingApprovalTask(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	u, _ := app.Users.List(context.Background())
	first := u[0]
	ctx := domain.WithUser(context.Background(), &first)
	if _, err := app.Projects.Register(ctx, registerInputForTest()); err != nil {
		t.Fatal(err)
	}
	projs, _ := app.Projects.List(ctx, "")
	pid := projs[0].ID
	rr := ghJSON(t, app, cookie, csrf, http.MethodPost, "/api/projects/"+pid+"/launch", map[string]any{
		"agent": "native", "title": "Fix bug", "description": "Fix the off-by-one in parser.go",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("launch: %d %s", rr.Code, rr.Body.String())
	}
	tasks, _ := app.Tasks.List(ctx, pid, "", 10)
	if len(tasks) == 0 {
		t.Fatal("task not created")
	}
	if tasks[0].Status != domain.TaskAwaitingApproval {
		t.Fatalf("task must await explicit approval, got %s", tasks[0].Status)
	}
}

func registerInputForTest() projects.RegisterInput {
	return projects.RegisterInput{Name: "demoprj", InitLocalDir: true}
}

func TestEnvAccountEndpointValidatesEnvPresence(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	rr := ghJSON(t, app, cookie, csrf, http.MethodPost, "/api/github/accounts/env", map[string]any{
		"login": "", "token_env": "AKES_DEFINITELY_UNSET_VAR_42",
	})
	if rr.Code == http.StatusOK {
		t.Fatalf("unset env must be rejected: %s", rr.Body.String())
	}
}

func TestOAuthStateNilSessionRejected(t *testing.T) {
	app, _, _ := ghTestApp(t)
	state, err := RandomTokenHex(16)
	if err != nil {
		t.Fatal(err)
	}
	if app.OAuthStateSave(nil, state) {
		t.Fatal("nil session must be rejected")
	}
	if app.OAuthStateVerify(nil, state) {
		t.Fatal("nil session verify must be rejected")
	}
}

func TestOAuthStateSingleUse(t *testing.T) {
	app, _, _ := ghTestApp(t)
	u, _ := app.Users.List(context.Background())
	sess, err := app.Web.Sessions().Create(context.Background(), u[0].ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	state, err := RandomTokenHex(16)
	if err != nil {
		t.Fatal(err)
	}
	if !app.OAuthStateSave(sess, state) {
		t.Fatal("save failed")
	}
	if !app.OAuthStateVerify(sess, state) {
		t.Fatal("first verify must pass")
	}
	if app.OAuthStateVerify(sess, state) {
		t.Fatal("state must be single use")
	}
	// State bound to a different session must fail.
	if app.OAuthStateVerify(&web.Session{Token: "other"}, state) {
		t.Fatal("state must be session-bound")
	}
}

func TestGitHubDeviceStartRequiresConfiguredClientID(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	app.Config.GitHub.ClientID = ""
	app.Config.GitHub.DeviceClientID = ""

	rr := ghJSON(t, app, cookie, csrf, http.MethodPost, "/api/github/device/start", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when Client ID is missing, got %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "github.client_id") {
		t.Fatalf("expected actionable Client ID setup guidance, got %q", rr.Body.String())
	}
}

func TestGitHubDeviceFlowUsesConfiguredClientID(t *testing.T) {
	for _, tc := range []struct {
		name, clientID, deviceClientID, wantClientID string
	}{
		{name: "shared GitHub App client ID", clientID: "app-client", wantClientID: "app-client"},
		{name: "explicit device client override", clientID: "app-client", deviceClientID: "device-client", wantClientID: "device-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sawClientID := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/login/device/code" {
					t.Errorf("unexpected OAuth endpoint %q", r.URL.Path)
				}
				if err := r.ParseForm(); err != nil {
					t.Errorf("parse form: %v", err)
				}
				sawClientID = r.Form.Get("client_id") == tc.wantClientID
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"device_code":"device","user_code":"ABCD-EFGH","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			}))
			defer srv.Close()

			app, _, _ := ghTestApp(t)
			app.Config.GitHub.OAuthBaseURL = srv.URL
			app.Config.GitHub.ClientID = tc.clientID
			app.Config.GitHub.DeviceClientID = tc.deviceClientID
			if _, err := app.githubOAuth().StartDeviceFlow(context.Background()); err != nil {
				t.Fatalf("start device flow: %v", err)
			}
			if !sawClientID {
				t.Fatalf("device flow did not use configured client ID %q", tc.wantClientID)
			}
		})
	}
}

func TestStoreSecretsNeverInResponses(t *testing.T) {
	app, cookie, csrf := ghTestApp(t)
	u, _ := app.Users.List(context.Background())
	first := u[0]
	ctx := domain.WithUser(context.Background(), &first)
	s := app.ghAccountStore()
	const testAccess = "gho_LeakCanaryAccessTokenValue"
	const testRefresh = "ghr_LeakCanaryRefreshTokenValue"
	if _, err := s.SaveToken(ctx, github.SaveTokenInput{
		Login: "octo", AccessToken: testAccess, RefreshToken: testRefresh,
	}); err != nil {
		t.Fatal(err)
	}
	rr := ghJSON(t, app, cookie, csrf, http.MethodGet, "/api/github/status", nil)
	if strings.Contains(rr.Body.String(), "LeakCanary") {
		t.Fatal("token material leaked via API response")
	}
}
