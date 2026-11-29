package tests

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

func extractCSRF(t *testing.T, body []byte) string {
	t.Helper()
	m := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing csrf token in HTML")
	}
	return string(m[1])
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestMultiUserIsolationAndRBAC(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.SandboxMode = "none"
	cfg.Execution.AllowUnisolated = true

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer application.Close()

	ts := httptest.NewServer(application.Web.Handler())
	defer ts.Close()

	adminPass := "admin-super-secret-passphrase-15"
	alicePass := "alice-super-secret-passphrase-15"
	bobPass := "bob-super-secret-passphrase-15"

	adminCli := newClient(t)
	// 1. Clean install: /setup without valid bootstrap token must be rejected (403)
	resp, err := adminCli.PostForm(ts.URL+"/setup", url.Values{
		"bootstrap_token":  {"wrong-token"},
		"username":         {"attacker"},
		"password":         {adminPass},
		"password_confirm": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid bootstrap token on /setup, got %v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	bootTokBytes, err := os.ReadFile(filepath.Join(dir, ".akes.bootstrap.token"))
	if err != nil {
		t.Fatalf("read bootstrap token: %v", err)
	}
	// Valid bootstrap token creates first Admin and removes token file
	resp, err = adminCli.PostForm(ts.URL+"/setup", url.Values{
		"bootstrap_token":  {strings.TrimSpace(string(bootTokBytes))},
		"username":         {"boss"},
		"password":         {adminPass},
		"password_confirm": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()
	if _, err := os.Stat(filepath.Join(dir, ".akes.bootstrap.token")); !os.IsNotExist(err) {
		t.Fatalf("bootstrap token file must be deleted after setup, err=%v", err)
	}

	// Second /setup attempt must be rejected (redirected to /login)
	anonCli := newClient(t)
	resp, err = anonCli.PostForm(ts.URL+"/setup", url.Values{
		"username":         {"attacker"},
		"password":         {adminPass},
		"password_confirm": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("expected second /setup to redirect to /login, got %v", resp)
	}
	_ = resp.Body.Close()

	// Fetch admin CSRF
	resp, err = adminCli.Get(ts.URL + "/admin")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin failed: %v", err)
	}
	var adminBody bytes.Buffer
	_, _ = adminBody.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	adminCSRF := extractCSRF(t, adminBody.Bytes())

	// 2. Admin creates alice and bob via /admin/users (with re-auth)
	for _, uname := range []string{"alice", "bob"} {
		pw := alicePass
		if uname == "bob" {
			pw = bobPass
		}
		resp, err = adminCli.PostForm(ts.URL+"/admin/users", url.Values{
			"csrf_token":     {adminCSRF},
			"username":       {uname},
			"role":           {"user"},
			"temp_password":  {pw},
			"admin_password": {adminPass},
		})
		if err != nil || resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("create user %s failed: resp=%v err=%v", uname, resp, err)
		}
		_ = resp.Body.Close()
	}

	// 3. Alice logs in, must change temp password before accessing /
	aliceCli := newClient(t)
	resp, err = aliceCli.PostForm(ts.URL+"/login", url.Values{
		"username": {"alice"},
		"password": {alicePass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "/account") {
		t.Fatalf("expected alice login to force /account password change, got %v loc=%q", resp, resp.Header.Get("Location"))
	}
	_ = resp.Body.Close()

	resp, err = aliceCli.Get(ts.URL + "/account")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /account failed: %v", err)
	}
	var accBody bytes.Buffer
	_, _ = accBody.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	aliceCSRF := extractCSRF(t, accBody.Bytes())

	aliceNewPass := "alice-new-secret-passphrase-2026"
	resp, err = aliceCli.PostForm(ts.URL+"/account/password", url.Values{
		"csrf_token":       {aliceCSRF},
		"current_password": {alicePass},
		"new_password":     {aliceNewPass},
		"confirm_password": {aliceNewPass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("alice change password failed: %v", resp)
	}
	_ = resp.Body.Close()

	// Alice cannot access /admin -> 403 Forbidden
	resp, err = aliceCli.Get(ts.URL + "/admin")
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for alice on /admin, got %d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	// Bob logs in and changes temp password
	bobCli := newClient(t)
	resp, _ = bobCli.PostForm(ts.URL+"/login", url.Values{"username": {"bob"}, "password": {bobPass}})
	_ = resp.Body.Close()
	resp, _ = bobCli.Get(ts.URL + "/account")
	var bobAcc bytes.Buffer
	_, _ = bobAcc.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	bobCSRF := extractCSRF(t, bobAcc.Bytes())
	bobNewPass := "bob-new-secret-passphrase-2026"
	resp, _ = bobCli.PostForm(ts.URL+"/account/password", url.Values{
		"csrf_token":       {bobCSRF},
		"current_password": {bobPass},
		"new_password":     {bobNewPass},
		"confirm_password": {bobNewPass},
	})
	_ = resp.Body.Close()

	// Refresh CSRF after password change (session rotated!)
	resp, _ = aliceCli.Get(ts.URL + "/")
	var aliceHome bytes.Buffer
	_, _ = aliceHome.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	aliceCSRF = extractCSRF(t, aliceHome.Bytes())

	resp, _ = bobCli.Get(ts.URL + "/")
	var bobHome bytes.Buffer
	_, _ = bobHome.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	bobCSRF = extractCSRF(t, bobHome.Bytes())

	// 4. Seed isolated resources for Alice and Bob
	ctx := context.Background()
	aliceUser, _ := application.Users.GetByUsername(ctx, "alice")
	bobUser, _ := application.Users.GetByUsername(ctx, "bob")
	adminUser, _ := application.Users.GetByUsername(ctx, "boss")

	aliceCtx := domain.WithUser(ctx, aliceUser)
	bobCtx := domain.WithUser(ctx, bobUser)
	adminCtx := domain.WithUser(ctx, adminUser)

	// Same slug "shared-slug" must work independently for Alice and Bob
	aliceProj, err := application.Projects.Register(aliceCtx, projects.RegisterInput{Name: "Shared Slug", InitLocalDir: true})
	if err != nil {
		t.Fatalf("alice register project: %v", err)
	}
	bobProj, err := application.Projects.Register(bobCtx, projects.RegisterInput{Name: "Shared Slug", InitLocalDir: true})
	if err != nil {
		t.Fatalf("bob register project with same slug: %v", err)
	}
	if aliceProj.ID == bobProj.ID || aliceProj.LocalPath == bobProj.LocalPath {
		t.Fatalf("projects must be isolated by ID and path: %+v vs %+v", aliceProj, bobProj)
	}

	// Global user memory must be isolated per user (including FTS5!)
	aliceMem, err := application.Memory.Save(aliceCtx, memory.SaveInput{
		Scope:        domain.MemoryScopeUser,
		Category:     "secret",
		CanonicalKey: "alice_secret_key",
		Title:        "Alice Secret Token",
		Content:      "ALICE_SYNTHETIC_SECRET_XYZ",
		Status:       domain.MemoryStatusActive,
		Source:       "user",
	})
	if err != nil {
		t.Fatalf("alice save memory: %v", err)
	}

	// Bob and Admin searching FTS5 for ALICE_SYNTHETIC_SECRET_XYZ must get 0 results!
	for _, tc := range []struct {
		name string
		c    context.Context
	}{
		{"bob", bobCtx},
		{"admin", adminCtx},
	} {
		hits, err := application.Memory.Search(tc.c, memory.SearchFilter{Query: "ALICE_SYNTHETIC_SECRET_XYZ", Limit: 10})
		if err != nil || len(hits) != 0 {
			t.Fatalf("%s must not see alice's global memory in FTS5, got %+v err=%v", tc.name, hits, err)
		}
		if _, err := application.Memory.Get(tc.c, aliceMem.ID); err == nil {
			t.Fatalf("%s must not read alice's memory by ID", tc.name)
		}
	}

	// Attachments: identical file uploaded by Alice and Bob must NOT cross-user deduplicate, and Bob/Admin cannot fetch Alice's attachment ID!
	uploadFor := func(cli *http.Client, csrfTok string) string {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", "secret.txt")
		_, _ = fw.Write([]byte("identical-secret-payload"))
		_ = mw.Close()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/attachments", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-CSRF-Token", csrfTok)
		r, err := cli.Do(req)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("upload failed: %v %v", r, err)
		}
		var out bytes.Buffer
		_, _ = out.ReadFrom(r.Body)
		_ = r.Body.Close()
		m := regexp.MustCompile(`"id":"([^"]+)"`).FindSubmatch(out.Bytes())
		if len(m) != 2 {
			t.Fatalf("missing attachment id in %s", out.String())
		}
		return string(m[1])
	}
	aliceAttID := uploadFor(aliceCli, aliceCSRF)
	bobAttID := uploadFor(bobCli, bobCSRF)
	if aliceAttID == bobAttID {
		t.Fatalf("cross-user attachment deduplication leaked same ID %s", aliceAttID)
	}
	for _, tc := range []struct {
		name string
		cli  *http.Client
	}{
		{"bob", bobCli},
		{"admin", adminCli},
	} {
		r, _ := tc.cli.Get(ts.URL + "/attachments/" + aliceAttID)
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("%s must get 404 for alice's attachment, got %d", tc.name, r.StatusCode)
		}
		_ = r.Body.Close()
	}

	// Conversation & SSE isolation: Bob/Admin cannot subscribe to Alice's SSE stream
	aliceConv, err := application.Conversation.CreateConversation(aliceCtx, aliceProj.ID, "Alice Private", "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		cli  *http.Client
	}{
		{"bob", bobCli},
		{"admin", adminCli},
	} {
		r, _ := tc.cli.Get(ts.URL + "/api/conversations/" + aliceConv.ID + "/stream")
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("%s must get 404 on alice's SSE stream, got %d", tc.name, r.StatusCode)
		}
		_ = r.Body.Close()

		// DEF-G7-004: Bob and Admin cannot stop Alice's conversation
		csrfTok := bobCSRF
		if tc.name == "admin" {
			csrfTok = adminCSRF
		}
		rStop, _ := tc.cli.PostForm(ts.URL+"/api/conversations/"+aliceConv.ID+"/stop", url.Values{"csrf_token": {csrfTok}})
		if rStop.StatusCode != http.StatusNotFound {
			t.Fatalf("%s must get 404 stopping alice's conversation, got %d", tc.name, rStop.StatusCode)
		}
		_ = rStop.Body.Close()
	}

	// DEF-G7-001: Bob and Admin cannot register a project pointing to Alice's repo or data_dir
	for _, badPath := range []string{aliceProj.LocalPath, dir, filepath.Join(dir, "akes.db")} {
		rProj, _ := bobCli.PostForm(ts.URL+"/projects", url.Values{
			"csrf_token": {bobCSRF},
			"name":       {"EscapeAttempt"},
			"local_path": {badPath},
		})
		if rProj.StatusCode != http.StatusBadRequest {
			t.Fatalf("bob registering project with %q must fail with 400, got %d", badPath, rProj.StatusCode)
		}
		_ = rProj.Body.Close()
	}

	// DEF-G7-002: Bob and Admin cannot read Alice's task diff/log/review
	aliceTask, err := application.Tasks.CreateDraft(aliceCtx, tasks.DraftInput{
		ProjectID:   aliceProj.ID,
		Title:       "Alice Private Task",
		Description: "Secret task",
	})
	if err != nil {
		t.Fatalf("alice create task: %v", err)
	}
	for _, tc := range []struct {
		name string
		cli  *http.Client
	}{
		{"bob", bobCli},
		{"admin", adminCli},
	} {
		for _, suffix := range []string{"/diff", "/log", "/review"} {
			rT, _ := tc.cli.Get(ts.URL + "/tasks/" + aliceTask.ID + suffix)
			if rT.StatusCode != http.StatusNotFound {
				t.Fatalf("%s must get 404 on alice task %s, got %d", tc.name, suffix, rT.StatusCode)
			}
			_ = rT.Body.Close()
		}
	}

	// DEF-G7-003: Regular user (Bob) cannot modify system settings, and /settings/backup is disabled in web UI
	rSys, _ := bobCli.PostForm(ts.URL+"/settings", url.Values{
		"csrf_token":       {bobCSRF},
		"sandbox_mode":     {"none"},
		"allow_unisolated": {"on"},
	})
	if rSys.StatusCode != http.StatusForbidden {
		t.Fatalf("bob POST /settings must return 403 Forbidden, got %d", rSys.StatusCode)
	}
	_ = rSys.Body.Close()

	rBak, _ := bobCli.PostForm(ts.URL+"/settings/backup", url.Values{"csrf_token": {bobCSRF}})
	if rBak.StatusCode != http.StatusNotFound && rBak.StatusCode != http.StatusMethodNotAllowed && rBak.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /settings/backup must be disabled/denied, got %d", rBak.StatusCode)
	}
	_ = rBak.Body.Close()

	// DEF-G7-005: Regular user (Bob) cannot register arbitrary local/private endpoint without admin policy
	rLocal, _ := bobCli.PostForm(ts.URL+"/providers", url.Values{
		"csrf_token":            {bobCSRF},
		"name":                  {"LocalProbe"},
		"kind":                  {"local"},
		"base_url":              {"http://127.0.0.1:8080/v1"},
		"model_id":              {"llama3"},
		"allow_private_network": {"on"},
	})
	if rLocal.StatusCode != http.StatusForbidden {
		t.Fatalf("bob creating unapproved local endpoint must return 403 Forbidden, got %d", rLocal.StatusCode)
	}
	_ = rLocal.Body.Close()

	// 5. Blocking Alice revokes her sessions immediately; blocking last admin is rejected!
	resp, err = adminCli.PostForm(ts.URL+"/admin/users/"+aliceUser.ID+"/block", url.Values{
		"csrf_token":     {adminCSRF},
		"admin_password": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("block alice failed: %v", resp)
	}
	_ = resp.Body.Close()

	// Alice's next request must be rejected (redirected to /login)
	resp, err = aliceCli.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("blocked alice must be logged out immediately, got %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_ = resp.Body.Close()

	// Blocking last active admin must fail with 400
	resp, err = adminCli.PostForm(ts.URL+"/admin/users/"+adminUser.ID+"/block", url.Values{
		"csrf_token":     {adminCSRF},
		"admin_password": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when blocking last active admin, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Verify minimum password length enforcement (15 chars)
	if _, err := security.HashPassword("too-short-14!!"); err == nil {
		t.Fatal("expected HashPassword to reject <15 char password")
	}
}
