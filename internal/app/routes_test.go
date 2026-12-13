package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execution"
	"github.com/AVP-Dev/akes/internal/gateway"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/terminal"
)

func TestChatPageDataIncludesOwnedAttachmentMetadata(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	conv, err := app.Conversation.CreateConversation(ctx, "", "Attachments", "ru")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	att, err := app.Attachments.Save(ctx, conv.ID, "", "notes.txt", strings.NewReader("hello attachment"))
	if err != nil {
		t.Fatalf("save attachment: %v", err)
	}
	if _, err := app.Conversation.AppendMessage(ctx, conversation.StoredMessage{
		Conversation:  conv.ID,
		Role:          "user",
		Content:       "See attached",
		AttachmentIDs: []string{att.ID},
	}); err != nil {
		t.Fatalf("append message: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/?conv="+conv.ID, nil)
	data := app.loadPageData(ctx, "chat", req).(map[string]any)
	got := data["MessageAttachments"].(map[string]attachments.Attachment)[att.ID]
	if got.ID != att.ID || got.SafeName != "notes.txt" || got.SizeBytes != int64(len("hello attachment")) || got.Kind != "text" {
		t.Fatalf("chat page attachment metadata mismatch: %+v", got)
	}
}

func TestHandleListConversationsReturnsOwnedSidebarList(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	conv, err := app.Conversation.CreateConversation(ctx, "", "History one", "ru")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	if _, err := app.Conversation.AppendMessage(ctx, conversation.StoredMessage{
		Conversation: conv.ID,
		Role:         "user",
		Content:      "hello",
	}); err != nil {
		t.Fatalf("append message: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/conversations?limit=500", nil)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	app.handleListConversations(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list conversations status = %d, want 200", rr.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	list, ok := got["conversations"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("expected 1 conversation, got %+v", got)
	}
	item, ok := list[0].(map[string]any)
	if !ok || item["id"] != conv.ID || item["title"] != "History one" {
		t.Fatalf("unexpected conversation payload: %+v", item)
	}
	if _, ok := item["updated_at"]; !ok {
		t.Fatalf("conversation payload must include updated_at for unread tracking: %+v", item)
	}
	if _, hasMessages := item["messages"]; hasMessages {
		t.Fatalf("list endpoint must not expose message content: %+v", item)
	}
}

func TestFilterTasksForQuickSearch(t *testing.T) {
	items := []tasks.Task{
		{ID: "tsk-1", Title: "Improve Sidebar", Description: "Keyboard navigation"},
		{ID: "tsk-2", Title: "Add Export", Summary: "CSV report"},
	}
	got := filterTasksForQuery(items, "  SIDEBAR ")
	if len(got) != 1 || got[0].ID != "tsk-1" {
		t.Fatalf("case-insensitive task search returned %+v", got)
	}
	if got := filterTasksForQuery(items, "not-found"); len(got) != 0 {
		t.Fatalf("unmatched task search returned %+v", got)
	}
	if got := filterTasksForQuery(items, ""); len(got) != len(items) {
		t.Fatalf("empty search should preserve the full list, got %+v", got)
	}
}

func newTestApp(t *testing.T) *Application {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.ResolveStoragePaths()
	cfg.Auth.Username = "admin"
	cfg.Auth.SessionSecret = strings.Repeat("a", 32)
	cfg.LLM.Chat.ModelID = "initial-model"
	cfg.Execution.SandboxMode = "auto"

	app, err := New(cfg, filepath.Join(tmp, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	t.Cleanup(func() {
		app.Close()
	})
	return app
}

func postSettingsForm(app *Application, vals url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	app.handleUpdateSettings(rr, req)
	return rr
}

func TestHandleUpdateSettingsRejectsInvalidConfigAndPreservesRunningState(t *testing.T) {
	app := newTestApp(t)
	origModel := app.Config.LLM.Chat.ModelID
	origSandbox := app.Config.Execution.SandboxMode

	// Invalid sandbox_mode + new model ID should fail validation and NOT apply new model ID.
	rr := postSettingsForm(app, url.Values{
		"llm_model_id": {"should-not-apply"},
		"sandbox_mode": {"invalid-sandbox"},
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got %d (loc=%q body=%q)", rr.Code, rr.Header().Get("Location"), rr.Body.String())
	}
	if app.Config.LLM.Chat.ModelID != origModel || app.Config.Execution.SandboxMode != origSandbox {
		t.Fatalf("running config mutated on validation failure: model=%q sandbox=%q", app.Config.LLM.Chat.ModelID, app.Config.Execution.SandboxMode)
	}
	if _, err := os.Stat(filepath.Join(app.Config.Storage.DataDir, "akes.runtime.yaml")); !os.IsNotExist(err) {
		t.Fatalf("runtime overrides file should not exist after failed validation, err=%v", err)
	}

	// Out-of-range numeric field should also be rejected without mutating running state.
	rr2 := postSettingsForm(app, url.Values{
		"llm_model_id":      {"should-not-apply-2"},
		"llm_context_limit": {"100"},
	})
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for invalid context limit, got %d", rr2.Code)
	}
	if app.Config.LLM.Chat.ModelID != origModel {
		t.Fatalf("running config mutated on numeric validation failure: model=%q", app.Config.LLM.Chat.ModelID)
	}
}

func TestHandleUpdateSettingsTimezonePartialPostPreservesCheckboxes(t *testing.T) {
	app := newTestApp(t)
	// Seed checkbox-backed settings as the full settings form would when on.
	allow := true
	app.Config.LLM.Chat.SupportsTools = true
	app.Config.LLM.Chat.SupportsVision = true
	app.Config.ASR.Enabled = true
	app.Config.Policy.AllowUnrestricted = &allow
	app.Config.Execution.AllowUnisolated = true
	app.Config.Execution.AllowNetworkInSandbox = true

	// Standalone timezone form posts only the timezone field (ADR-039).
	rr := postSettingsForm(app, url.Values{"timezone": {"Europe/Moscow"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect after timezone save, got %d body=%q", rr.Code, rr.Body.String())
	}
	if app.Config.UI.Timezone != "Europe/Moscow" {
		t.Fatalf("timezone not applied: %q", app.Config.UI.Timezone)
	}
	if !app.Config.LLM.Chat.SupportsTools || !app.Config.LLM.Chat.SupportsVision {
		t.Fatal("partial timezone post cleared LLM support checkboxes")
	}
	if !app.Config.ASR.Enabled {
		t.Fatal("partial timezone post cleared ASR enabled")
	}
	if app.Config.Policy.AllowUnrestricted == nil || !*app.Config.Policy.AllowUnrestricted {
		t.Fatal("partial timezone post cleared policy allow-unrestricted")
	}
	if !app.Config.Execution.AllowUnisolated || !app.Config.Execution.AllowNetworkInSandbox {
		t.Fatal("partial timezone post cleared execution checkboxes")
	}

	// Invalid timezone must be rejected before anything applies.
	rr = postSettingsForm(app, url.Values{"timezone": {"Mars/Olympus"}})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid timezone, got %d", rr.Code)
	}
	if app.Config.UI.Timezone != "Europe/Moscow" {
		t.Fatalf("invalid timezone mutated running config: %q", app.Config.UI.Timezone)
	}
}

func TestHandleUpdateSettingsSaveErrorPreservesRunningState(t *testing.T) {
	app := newTestApp(t)
	origModel := app.Config.LLM.Chat.ModelID

	// Force SaveRuntimeOverrides() to fail by making akes.runtime.yaml a directory.
	rtPath := filepath.Join(app.Config.Storage.DataDir, "akes.runtime.yaml")
	if err := os.MkdirAll(rtPath, 0o750); err != nil {
		t.Fatal(err)
	}

	rr := postSettingsForm(app, url.Values{
		"llm_model_id": {"new-model-unpersisted"},
		"sandbox_mode": {"auto"},
	})
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 Internal Server Error on save failure, got %d (loc=%q)", rr.Code, rr.Header().Get("Location"))
	}
	if app.Config.LLM.Chat.ModelID != origModel {
		t.Fatalf("running config mutated despite SaveRuntimeOverrides failure: model=%q", app.Config.LLM.Chat.ModelID)
	}
}

func TestHandleUpdateSettingsValidAppliesAndPersists(t *testing.T) {
	app := newTestApp(t)
	rr := postSettingsForm(app, url.Values{
		"llm_model_id":           {"verified-model"},
		"llm_supports_tools":     {"on"},
		"sandbox_mode":           {"auto"},
		"max_llm_calls_per_task": {"25"},
	})
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/settings?notice=saved" {
		t.Fatalf("expected 303 redirect to /settings?notice=saved, got %d loc=%q body=%q", rr.Code, rr.Header().Get("Location"), rr.Body.String())
	}
	if app.Config.LLM.Chat.ModelID != "verified-model" || !app.Config.LLM.Chat.SupportsTools || app.Config.Execution.MaxLLMCallsPerTask != 25 {
		t.Fatalf("config not applied: %+v", app.Config.LLM.Chat)
	}
	if _, err := os.Stat(filepath.Join(app.Config.Storage.DataDir, "akes.runtime.yaml")); err != nil {
		t.Fatalf("expected akes.runtime.yaml to be persisted: %v", err)
	}
}

func TestAdminCanSaveGitHubClientIDWithDefaultTaskBudgets(t *testing.T) {
	app := newTestApp(t)
	app.Config.Execution.MaxLLMCallsPerTask = 0
	app.Config.Execution.MaxTokensPerTask = 0

	rr := postSettingsForm(app, url.Values{
		"github_client_id":       {"Ov23liConfiguredClientID"},
		"max_llm_calls_per_task": {"0"},
		"max_tokens_per_task":    {"0"},
	})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected settings save to accept default budgets, got %d: %s", rr.Code, rr.Body.String())
	}
	if app.Config.GitHub.ClientID != "Ov23liConfiguredClientID" {
		t.Fatalf("GitHub Client ID was not saved: %q", app.Config.GitHub.ClientID)
	}
	page := app.loadAdminPageData(context.Background())
	if page.Config.Execution.MaxLLMCallsPerTask != execution.DefaultMaxLLMCallsPerTask ||
		page.Config.Execution.MaxTokensPerTask != execution.DefaultMaxTokensPerTask {
		t.Fatalf("admin form should show effective task-budget defaults, got calls=%d tokens=%d",
			page.Config.Execution.MaxLLMCallsPerTask, page.Config.Execution.MaxTokensPerTask)
	}
}

func TestSyncModelSelectionKeepsSettingsAndChatAligned(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)

	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name:    "Local Ollama",
		Kind:    "local",
		BaseURL: "http://127.0.0.1:11434/v1",
		ModelID: "llama3.1:8b",
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	conv, err := app.Conversation.CreateConversation(ctx, "", "Test", "ru")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}

	// Simulate user picking a model in Chat -> updates conversation, user default, and connection.
	form := url.Values{
		"connection_id": {conn.ID},
		"model_id":      {"deepseek-r1:14b"},
	}
	req := httptest.NewRequest(http.MethodPost, "/conversations/"+conv.ID+"/model", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetPathValue("id", conv.ID)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	app.handleSwitchConversationModel(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON from handleSwitchConversationModel, got %d: %s", rr.Code, rr.Body.String())
	}

	gotConn, err := app.Providers.GetConnection(ctx, conn.ID)
	if err != nil || gotConn.ModelID != "deepseek-r1:14b" {
		t.Fatalf("expected connection model to sync to deepseek-r1:14b, got %q (err=%v)", gotConn.ModelID, err)
	}

	// Simulate user changing model in Settings -> updates user & conversation roles so Chat sees it immediately.
	app.syncModelSelection(ctx, conn.ID, "qwen2.5-coder:7b")
	resolved, ok, err := app.Providers.ResolveEffectiveRole(ctx, "conversation", "", conv.ID, "")
	if err != nil || !ok || resolved.ModelID != "qwen2.5-coder:7b" {
		t.Fatalf("expected conversation role to sync to qwen2.5-coder:7b, got %+v ok=%v err=%v", resolved, ok, err)
	}
}

func TestParseTemperatureSettingsDefaultsOffAndParsesExplicitChoice(t *testing.T) {
	defaultRequest := httptest.NewRequest(http.MethodPost, "/providers", strings.NewReader(""))
	defaultRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	temp, enabled, provided, err := parseTemperatureSettings(defaultRequest)
	if err != nil || enabled || provided || temp != nil {
		t.Fatalf("unexpected default temperature settings: temp=%v enabled=%t provided=%t err=%v", temp, enabled, provided, err)
	}

	configured := httptest.NewRequest(http.MethodPost, "/providers", strings.NewReader("use_temperature=on&temperature=0.35"))
	configured.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	temp, enabled, provided, err = parseTemperatureSettings(configured)
	if err != nil || !enabled || !provided || temp == nil || *temp != 0.35 {
		t.Fatalf("unexpected explicit temperature settings: temp=%v enabled=%t provided=%t err=%v", temp, enabled, provided, err)
	}

	invalid := httptest.NewRequest(http.MethodPost, "/providers", strings.NewReader("use_temperature=on"))
	invalid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, _, _, err = parseTemperatureSettings(invalid); err == nil {
		t.Fatal("enabling temperature without a value should fail validation")
	}
}

func TestApproveTerminalActionContinuesInBackgroundAfterAllResolved(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)

	var llmCalls atomic.Int32
	doneCh := make(chan []map[string]any, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if m["role"] == "tool" {
				if id, _ := m["tool_call_id"].(string); id == "" {
					http.Error(w, `{"error":"orphaned tool message without tool_call_id"}`, http.StatusBadRequest)
					return
				}
			}
		}
		llmCalls.Add(1)
		doneCh <- body.Messages
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"delta\":{\"content\":\"Все действия выполнены в фоне.\"}}]}\n\ndata: [DONE]\n\n", body.Model)
	}))
	defer srv.Close()

	app.cfgMu.Lock()
	app.Config.Execution.AllowedLocalEndpoints = []string{srv.URL}
	app.cfgMu.Unlock()
	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Mock OpenAI", Kind: "local", BaseURL: srv.URL + "/v1", ModelID: "mock-model", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	if err := app.Providers.SetRoleProfile(ctx, "user", "", "conversation", conn.ID, "mock-model", ""); err != nil {
		t.Fatalf("set role: %v", err)
	}

	conv, err := app.Conversation.CreateConversation(ctx, "", "Cleanup", "ru")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	_, _ = app.Conversation.AppendMessage(ctx, conversation.StoredMessage{Conversation: conv.ID, Role: "user", Content: "приступай"})
	_, _ = app.Conversation.AppendMessage(ctx, conversation.StoredMessage{Conversation: conv.ID, Role: "assistant", Content: "Ожидаю подтверждения двух команд."})

	act1 := app.TerminalActions.Create(u.ID, conv.ID, "mkdir", []string{"-p", "dir_one"}, "create first", terminal.RiskAssessment{Level: "medium"})
	act2 := app.TerminalActions.Create(u.ID, conv.ID, "mkdir", []string{"-p", "dir_two"}, "create second", terminal.RiskAssessment{Level: "medium"})

	// Approve action #1 while #2 is still pending: should NOT trigger continuation yet.
	req1 := httptest.NewRequest(http.MethodPost, "/api/terminal/actions/"+act1.ID+"/approve", nil)
	req1.SetPathValue("id", act1.ID)
	req1 = req1.WithContext(ctx)
	rr1 := httptest.NewRecorder()
	app.handleApproveTerminalAction(rr1, req1)
	if rr1.Code != http.StatusOK {
		t.Fatalf("approve #1 expected 200, got %d: %s", rr1.Code, rr1.Body.String())
	}
	time.Sleep(80 * time.Millisecond)
	if got := llmCalls.Load(); got != 0 {
		t.Fatalf("expected 0 LLM calls while second action is still pending, got %d", got)
	}

	// Reject action #2 (last pending): should trigger background continuation once.
	req2 := httptest.NewRequest(http.MethodPost, "/api/terminal/actions/"+act2.ID+"/reject", nil)
	req2.SetPathValue("id", act2.ID)
	req2 = req2.WithContext(ctx)
	rr2 := httptest.NewRecorder()
	app.handleRejectTerminalAction(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("reject #2 expected 200, got %d: %s", rr2.Code, rr2.Body.String())
	}

	var sent []map[string]any
	select {
	case sent = <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background continuation LLM call")
	}

	// Wait briefly for the assistant reply to be persisted.
	deadline := time.Now().Add(3 * time.Second)
	var msgs []conversation.StoredMessage
	for time.Now().Before(deadline) {
		msgs, err = app.Conversation.ListMessages(ctx, conv.ID, 50)
		if err == nil && len(msgs) >= 5 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(msgs) < 5 {
		t.Fatalf("expected >= 5 messages (including background assistant reply), got %d", len(msgs))
	}
	userMsgs := 0
	for _, m := range msgs {
		if m.Role == "user" {
			userMsgs++
			if strings.Contains(m.Content, "Разрешаю выполнение команды") {
				t.Fatalf("unexpected synthetic user confirmation message in chat history: %q", m.Content)
			}
		}
	}
	if userMsgs != 1 {
		t.Fatalf("expected only original user message (1), got %d", userMsgs)
	}
	if got := llmCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 background continuation LLM call, got %d", got)
	}
	if last := sent[len(sent)-1]; last["role"] != "user" {
		t.Fatalf("expected sanitized final prompt message to have role=user, got %+v", last)
	}
}

func TestHandleApproveTerminalAction_ScopedGrantAndContinuing(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	termStore := app.TerminalActions
	termStore.SetCommandRunner(func(_ context.Context, _ string, cmd string, args []string) (string, int, error) {
		return "mock ok: " + cmd + " " + strings.Join(args, " "), 0, nil
	})
	ctx := domain.WithUser(context.Background(), u)

	act := termStore.Create(u.ID, "conv_grant", "docker", []string{"stop", "old-api"}, "Stop old-api", terminal.RiskAssessment{Level: "high", Risks: "Stops container"})
	body := strings.NewReader(`{"grant_mode":"session","exclusions":["akes"]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/actions/"+act.ID+"/approve", body)
	req.SetPathValue("id", act.ID)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	app.handleApproveTerminalAction(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Status     string                    `json:"status"`
		Continuing bool                      `json:"continuing"`
		Grant      *terminal.PermissionGrant `json:"grant"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "completed" || resp.Grant == nil || resp.Grant.GrantMode != "session" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if blocked, _, _ := termStore.EvaluatePolicyAndGrants(u.ID, "conv_grant", "docker", []string{"stop", "akes-core"}); !blocked {
		t.Fatal("expected exclusion for akes-core to block")
	}
	if blocked, grant, _ := termStore.EvaluatePolicyAndGrants(u.ID, "conv_grant", "docker", []string{"rm", "old-api"}); blocked || grant == nil {
		t.Fatalf("expected session grant to allow docker rm old-api, got blocked=%v grant=%+v", blocked, grant)
	}
}

func TestChatWelcomeUnifiedTopbarEmptyDraftExclusionAndFolderButton(t *testing.T) {
	app := newTestApp(t)
	pass := "correct-horse-battery-staple-15"
	hash, err := security.HashPassword(pass)
	if err != nil {
		t.Fatal(err)
	}
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", hash, "ru", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), u)

	projDir := filepath.Join(app.Config.Storage.DataDir, "repositories", u.ID, "demo-proj")
	proj, err := app.Projects.Register(ctx, projects.RegisterInput{
		Name:         "Demo Project",
		LocalPath:    projDir,
		InitLocalDir: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	h := app.Web.Handler()

	// Authenticate session via /login.
	loginForm := url.Values{"username": {"admin"}, "password": {pass}}
	reqLogin := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(loginForm.Encode()))
	reqLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rrLogin := httptest.NewRecorder()
	h.ServeHTTP(rrLogin, reqLogin)
	if rrLogin.Code != http.StatusSeeOther {
		t.Fatalf("login failed: %d %s", rrLogin.Code, rrLogin.Body.String())
	}
	cookies := rrLogin.Result().Cookies()

	doGet := func(target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// 1. Repeated empty draft creation reuses the same draft ID and stays hidden from sidebar & /api/sync.
	draft1, err := app.Conversation.GetOrCreateEmptyDraft(ctx, "", "", "ru")
	if err != nil {
		t.Fatal(err)
	}
	draft2, err := app.Conversation.GetOrCreateEmptyDraft(ctx, "", "", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if draft1.ID != draft2.ID {
		t.Fatalf("expected repeated empty draft request to reuse %q, got %q", draft1.ID, draft2.ID)
	}
	sidebarConvs, err := app.Conversation.ListSidebarConversations(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(sidebarConvs) != 0 {
		t.Fatalf("expected 0 sidebar conversations for empty drafts, got %+v", sidebarConvs)
	}
	rrSync := doGet("/api/sync")
	if rrSync.Code != http.StatusOK || strings.Contains(rrSync.Body.String(), draft1.ID) {
		t.Fatalf("expected empty draft %q absent from /api/sync, got %s", draft1.ID, rrSync.Body.String())
	}

	// 2. Render empty welcome page (/): unified topbar + compact folder button (no "Без проекта" button text) + clean composer.
	rrWelcome := doGet("/")
	if rrWelcome.Code != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", rrWelcome.Code)
	}
	welcomeHTML := rrWelcome.Body.String()
	for _, needle := range []string{
		`class="workspace-header"`,
		`id="akes-project-btn"`,
		`class="project-trigger-btn"`,
		`#ico-folder`,
		`class="composer composer-welcome"`,
		`id="akes-voice-btn"`,
	} {
		if !strings.Contains(welcomeHTML, needle) {
			t.Fatalf("welcome HTML missing %q", needle)
		}
	}
	if strings.Contains(welcomeHTML, `class="project-trigger-btn has-project"`) {
		t.Fatalf("welcome HTML should not mark project trigger active when no project is selected")
	}
	// Composer footer must not embed inline project select or welcome model button anymore.
	welcomeIdx := strings.Index(welcomeHTML, `class="composer composer-welcome"`)
	if welcomeIdx < 0 {
		t.Fatal("missing .composer-welcome")
	}
	composerSlice := welcomeHTML[welcomeIdx:]
	if strings.Contains(composerSlice, `id="akes-welcome-project"`) || strings.Contains(composerSlice, `id="akes-welcome-model-btn"`) {
		t.Fatalf("welcome composer must not contain project or model selectors inside input card: %s", composerSlice)
	}

	// 3. Persist one message in draft -> appears in sidebar; bind project -> folder button shows accent + project name.
	if _, err := app.Conversation.AppendMessage(ctx, conversation.StoredMessage{
		Conversation: draft1.ID,
		Role:         "user",
		Content:      "Привет",
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.Conversation.UpdateConversationProject(ctx, draft1.ID, proj.ID); err != nil {
		t.Fatal(err)
	}
	rrActive := doGet("/?conv=" + draft1.ID)
	if rrActive.Code != http.StatusOK {
		t.Fatalf("GET /?conv expected 200, got %d", rrActive.Code)
	}
	activeHTML := rrActive.Body.String()
	for _, needle := range []string{
		`data-conv-row="` + draft1.ID + `"`,
		`class="project-trigger-btn has-project"`,
		`<span class="project-trigger-name">Demo Project</span>`,
	} {
		if !strings.Contains(activeHTML, needle) {
			t.Fatalf("active HTML missing %q", needle)
		}
	}

	rrSyncConv := doGet("/api/sync?conv=" + draft1.ID)
	if rrSyncConv.Code != http.StatusOK {
		t.Fatalf("GET /api/sync?conv expected 200, got %d", rrSyncConv.Code)
	}
	syncBody := rrSyncConv.Body.String()
	for _, needle := range []string{
		`"conversation":{`,
		`"project_id":"` + proj.ID + `"`,
		`"active_connection_id":`,
		`"active_model_id":`,
		`"messages":[`,
	} {
		if !strings.Contains(syncBody, needle) {
			t.Fatalf("/api/sync?conv missing %q in %s", needle, syncBody)
		}
	}
}

func TestHandleCreateProviderAutoDisambiguatesBlankAndPresetNames(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)

	postForm := func(form string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/providers", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = req.WithContext(ctx)
		rr := httptest.NewRecorder()
		app.handleCreateProvider(rr, req)
		return rr
	}

	if rr := postForm("provider_preset=openrouter&kind=cloud_api"); rr.Code != http.StatusSeeOther {
		t.Fatalf("first openrouter create expected 303, got %d (%s)", rr.Code, rr.Body.String())
	}
	if rr := postForm("provider_preset=openrouter&kind=cloud_api"); rr.Code != http.StatusSeeOther {
		t.Fatalf("second openrouter create without explicit name expected 303, got %d (%s)", rr.Code, rr.Body.String())
	}
	if rr := postForm("provider_preset=custom&kind=cloud_api&base_url=https%3A%2F%2Fapi.example.org%2Fv1"); rr.Code != http.StatusSeeOther {
		t.Fatalf("custom create with host fallback expected 303, got %d (%s)", rr.Code, rr.Body.String())
	}

	conns, err := app.Providers.ListConnections(ctx)
	if err != nil {
		t.Fatalf("list connections: %v", err)
	}
	names := make(map[string]bool, len(conns))
	for _, c := range conns {
		names[c.Name] = true
	}
	for _, want := range []string{"OpenRouter", "OpenRouter (2)", "api.example.org"} {
		if !names[want] {
			t.Fatalf("expected connection %q in %+v", want, names)
		}
	}

	// Explicit custom duplicate name redirects cleanly with ?error= instead of raw 400 text.
	if rr := postForm("provider_preset=custom&kind=cloud_api&name=MyCustom&base_url=https%3A%2F%2Fapi.example.org%2Fv1"); rr.Code != http.StatusSeeOther {
		t.Fatalf("first explicit custom create expected 303, got %d", rr.Code)
	}
	dup := postForm("provider_preset=custom&kind=cloud_api&name=MyCustom&base_url=https%3A%2F%2Fapi.example.org%2Fv1")
	if dup.Code != http.StatusSeeOther || !strings.Contains(dup.Header().Get("Location"), "/settings?error=") {
		t.Fatalf("duplicate explicit name expected 303 to /settings?error=..., got %d loc=%q", dup.Code, dup.Header().Get("Location"))
	}
}

func TestHandleListProviderModelsPreservesManualModelID(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "OpenRouter", Kind: "cloud_api", ProviderPreset: "openrouter", BaseURL: "https://openrouter.ai/api/v1", ModelID: "vendor/custom-manual-model",
	})
	if err != nil {
		t.Fatalf("create conn: %v", err)
	}
	app.cacheProviderModels(conn.ID, []string{"vendor/listed-model"})

	req := httptest.NewRequest(http.MethodGet, "/api/providers/"+conn.ID+"/models?chat=1&cached=1", nil)
	req.SetPathValue("id", conn.ID)
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	app.handleListProviderModels(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var payload struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	hasListed, hasManual := false, false
	for _, m := range payload.Models {
		if m == "vendor/listed-model" {
			hasListed = true
		}
		if m == "vendor/custom-manual-model" {
			hasManual = true
		}
	}
	if !hasListed || !hasManual {
		t.Fatalf("expected both listed and manual model in %+v", payload.Models)
	}
}

func TestStreamConversationLastEventIDReplay(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	conv, err := app.Conversation.CreateConversation(ctx, "", "SSE Replay", "ru")
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}

	// Simulate a recently completed turn via direct cursor events saved into completedEvents on RunTurn completion.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Alpha \"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Beta\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	app.cfgMu.Lock()
	app.Config.Execution.AllowedLocalEndpoints = []string{srv.URL}
	app.cfgMu.Unlock()
	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Mock OpenAI", Kind: "local", BaseURL: srv.URL + "/v1", ModelID: "mock-model", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}
	if err := app.Providers.SetRoleProfile(ctx, "user", "", "conversation", conn.ID, "mock-model", ""); err != nil {
		t.Fatalf("set role: %v", err)
	}

	if _, err := app.Conversation.RunTurn(ctx, conv.ID, "Hello", nil); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	// First full replay (no Last-Event-ID): must emit id: lines and done event.
	req1 := httptest.NewRequest(http.MethodGet, "/api/conversations/"+conv.ID+"/stream", nil).WithContext(ctx)
	req1.SetPathValue("id", conv.ID)
	rr1 := httptest.NewRecorder()
	app.handleStreamConversation(rr1, req1)
	body1 := rr1.Body.String()
	if !strings.Contains(body1, "id: 1\n") || !strings.Contains(body1, `"type":"done"`) {
		t.Fatalf("expected SSE id framing and done event in replay, got:\n%s", body1)
	}

	// Resume from Last-Event-ID: 2 must skip seq <= 2 and still deliver remaining events up to done.
	req2 := httptest.NewRequest(http.MethodGet, "/api/conversations/"+conv.ID+"/stream", nil).WithContext(ctx)
	req2.SetPathValue("id", conv.ID)
	req2.Header.Set("Last-Event-ID", "2")
	rr2 := httptest.NewRecorder()
	app.handleStreamConversation(rr2, req2)
	body2 := rr2.Body.String()
	if strings.Contains(body2, "id: 1\n") || strings.Contains(body2, "id: 2\n") {
		t.Fatalf("expected Last-Event-ID: 2 to skip seq <= 2, got:\n%s", body2)
	}
	if !strings.Contains(body2, `"type":"done"`) {
		t.Fatalf("expected resumed SSE stream to still deliver terminal done event, got:\n%s", body2)
	}
}

func TestSettingsAdminGatingAndTranslatedNotices(t *testing.T) {
	app := newTestApp(t)
	adminUser, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	regularUser, err := app.Users.CreateUser(context.Background(), "alice", domain.RoleUser, "hash", false, "en", "dark")
	if err != nil {
		t.Fatalf("create regular user: %v", err)
	}

	adminSess, err := app.Web.Sessions().Create(context.Background(), adminUser.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create admin session: %v", err)
	}
	userSess, err := app.Web.Sessions().Create(context.Background(), regularUser.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create user session: %v", err)
	}

	h := app.Web.Handler()
	doGet := func(tok, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "akes_session", Value: tok})
		req.AddCookie(&http.Cookie{Name: "akes_lang", Value: "en"})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	userSettings := doGet(userSess.Token, "/settings")
	if userSettings.Code != http.StatusOK {
		t.Fatalf("non-admin GET /settings expected 200, got %d", userSettings.Code)
	}
	userBody := userSettings.Body.String()
	if strings.Contains(userBody, `data-settings-panel="system"`) || strings.Contains(userBody, `id="local-decision-models"`) || strings.Contains(userBody, `function akesFillStarterRules`) {
		t.Fatalf("non-admin GET /settings must omit system panel, #local-decision-models, and inline rules script")
	}

	userAdmin := doGet(userSess.Token, "/admin")
	if userAdmin.Code != http.StatusForbidden {
		t.Fatalf("non-admin GET /admin expected 403, got %d", userAdmin.Code)
	}

	adminPage := doGet(adminSess.Token, "/admin")
	if adminPage.Code != http.StatusOK {
		t.Fatalf("admin GET /admin expected 200, got %d", adminPage.Code)
	}
	adminBody := adminPage.Body.String()
	if !strings.Contains(adminBody, `id="system"`) || !strings.Contains(adminBody, `id="local-decision-models"`) {
		t.Fatalf("admin GET /admin must include #system panel and #local-decision-models")
	}
	if !strings.Contains(adminBody, "Database (&#43; WAL)") || !strings.Contains(adminBody, "not checked") || !strings.Contains(adminBody, "Full SQLite integrity check runs only when requested below.") {
		t.Fatalf("admin page should render fast database metadata without running a full integrity scan: %s", adminBody)
	}

	// Verify POST /settings/rules persists personal AGENTS.md instructions cleanly
	ruleVals := url.Values{
		"csrf_token":  {adminSess.CSRFToken},
		"enabled":     {"1"},
		"preset_name": {"agent-starter-kit"},
		"rules_text":  {"Verify tests before replying."},
		"next":        {"/settings?notice=rules_saved#assistant"},
	}
	ruleReq := httptest.NewRequest(http.MethodPost, "/settings/rules", strings.NewReader(ruleVals.Encode()))
	ruleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ruleReq.AddCookie(&http.Cookie{Name: "akes_session", Value: adminSess.Token})
	ruleRR := httptest.NewRecorder()
	h.ServeHTTP(ruleRR, ruleReq)
	if ruleRR.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/rules expected 303, got %d (%s)", ruleRR.Code, ruleRR.Body.String())
	}
	rulesCtx := domain.WithUser(context.Background(), adminUser)
	savedRules, err := app.Providers.GetUserRules(rulesCtx)
	if err != nil || !savedRules.Enabled || !strings.Contains(savedRules.RulesText, "Verify tests before replying.") {
		t.Fatalf("expected personal rules to persist and enable cleanly, got %+v err=%v", savedRules, err)
	}

	for _, tc := range []struct {
		path    string
		rawKey  string
		wantMsg string
	}{
		{"/settings?notice=provider_created", "provider_created", "Provider connection created."},
		{"/account?notice=password_updated", "password_updated", "Password updated."},
		{"/admin?notice=user_created", "user_created", "User created."},
	} {
		rr := doGet(adminSess.Token, tc.path)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", tc.path, rr.Code)
		}
		body := rr.Body.String()
		wantBanner := `<div class="alert alert-success">` + tc.wantMsg + `</div>`
		rawBanner := `<div class="alert alert-success">` + tc.rawKey + `</div>`
		if !strings.Contains(body, wantBanner) {
			t.Fatalf("GET %s missing translated notice banner %q", tc.path, wantBanner)
		}
		if strings.Contains(body, rawBanner) {
			t.Fatalf("GET %s leaked raw notice key %q", tc.path, tc.rawKey)
		}
	}
}

func TestCapabilityPrivacyActionPreservesControls(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	sess, err := app.Web.Sessions().Create(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := capabilities.Change(ctx, app.Store.DB(), func(s *capabilities.Settings) {
		s.Enabled = true
		s.DefaultOff = false
		s.LocalOnly = false
	}); err != nil {
		t.Fatalf("seed capabilities: %v", err)
	}

	h := app.Web.Handler()
	postCap := func(vals url.Values) *httptest.ResponseRecorder {
		vals.Set("csrf_token", sess.CSRFToken)
		req := httptest.NewRequest(http.MethodPost, "/settings/capabilities", strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	rr1 := postCap(url.Values{"action": {"privacy"}, "local_only": {"on"}})
	if rr1.Code != http.StatusSeeOther {
		t.Fatalf("privacy enable expected 303, got %d (%s)", rr1.Code, rr1.Body.String())
	}
	s1, err := capabilities.Load(ctx, app.Store.DB())
	if err != nil || !s1.LocalOnly || !s1.Enabled || s1.DefaultOff {
		t.Fatalf("expected LocalOnly=true with Enabled=true DefaultOff=false preserved, got %+v (err=%v)", s1, err)
	}

	rr2 := postCap(url.Values{"action": {"privacy"}})
	if rr2.Code != http.StatusSeeOther {
		t.Fatalf("privacy disable expected 303, got %d (%s)", rr2.Code, rr2.Body.String())
	}
	s2, err := capabilities.Load(ctx, app.Store.DB())
	if err != nil || s2.LocalOnly || !s2.Enabled || s2.DefaultOff {
		t.Fatalf("expected LocalOnly=false with Enabled=true DefaultOff=false preserved, got %+v (err=%v)", s2, err)
	}
}

func TestUpdateProviderRotatesAPIKeyInSameRequest(t *testing.T) {
	app := newTestApp(t)
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	ctx := domain.WithUser(context.Background(), u)
	sess, err := app.Web.Sessions().Create(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name:        "Cloud Provider",
		Kind:        "cloud_api",
		BaseURL:     "https://api.example.org/v1",
		ModelID:     "model-a",
		SecretValue: "sk-initial-key-1",
	})
	if err != nil {
		t.Fatalf("create connection: %v", err)
	}

	form := url.Values{
		"csrf_token": {sess.CSRFToken},
		"name":       {"Cloud Provider Updated"},
		"base_url":   {"https://api.example.org/v1"},
		"model_id":   {"model-b"},
		"auth_mode":  {"vault_secret"},
		"api_key":    {"sk-rotated-key-2"},
	}
	req := httptest.NewRequest(http.MethodPost, "/providers/"+conn.ID+"/update", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
	rr := httptest.NewRecorder()
	app.Web.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d (%s)", rr.Code, rr.Body.String())
	}

	gotConn, err := app.Providers.GetConnection(ctx, conn.ID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	if gotConn.Name != "Cloud Provider Updated" || gotConn.ModelID != "model-b" {
		t.Fatalf("unexpected updated connection: %+v", gotConn)
	}
	gotKey, err := app.Providers.ResolveAPIKey(ctx, gotConn)
	if err != nil || gotKey != "sk-rotated-key-2" {
		t.Fatalf("expected rotated API key sk-rotated-key-2, got %q (err=%v)", gotKey, err)
	}
}

func TestMemoryPageDefaultsToActiveAndCanFilterArchived(t *testing.T) {
	app := newTestApp(t)
	user, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), user)
	for _, entry := range []memory.SaveInput{
		{Scope: domain.MemoryScopeUser, Title: "active fact", Content: "keep this", Status: domain.MemoryStatusActive, Source: "user"},
		{Scope: domain.MemoryScopeUser, Title: "archived fact", Content: "hide this", Status: domain.MemoryStatusArchived, Source: "agent"},
	} {
		if _, err := app.Memory.Save(ctx, entry); err != nil {
			t.Fatalf("save memory: %v", err)
		}
	}
	load := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		data := app.loadPageData(ctx, "memory", req).(map[string]any)
		var titles []string
		for _, e := range data["Entries"].([]memory.Entry) {
			titles = append(titles, e.Title)
		}
		return strings.Join(titles, ",")
	}
	if got := load("/memory"); got != "active fact" {
		t.Fatalf("default memory view should show only active entries, got %q", got)
	}
	if got := load("/memory?status=archived"); got != "archived fact" {
		t.Fatalf("archived filter should show archived entries, got %q", got)
	}
	if got := load("/memory?status=all"); !strings.Contains(got, "active fact") || !strings.Contains(got, "archived fact") {
		t.Fatalf("all-status filter should include active and archived entries, got %q", got)
	}
}

func TestClearConversationHistoryIsUserScoped(t *testing.T) {
	app := newTestApp(t)
	u1, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := app.Users.CreateUser(context.Background(), "other", domain.RoleUser, "hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx1 := domain.WithUser(context.Background(), u1)
	ctx2 := domain.WithUser(context.Background(), u2)
	if _, err := app.Conversation.CreateConversation(ctx1, "", "Owned by admin", "en"); err != nil {
		t.Fatal(err)
	}
	other, err := app.Conversation.CreateConversation(ctx2, "", "Owned by other", "en")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := app.Conversation.ClearHistory(ctx1)
	if err != nil || deleted != 1 {
		t.Fatalf("expected one owned conversation cleared, got %d err=%v", deleted, err)
	}
	if _, err := app.Conversation.GetConversation(ctx2, other.ID); err != nil {
		t.Fatalf("other user's conversation must remain: %v", err)
	}
	if _, err := app.Conversation.ClearHistory(context.Background()); err == nil {
		t.Fatal("unauthenticated clear must fail")
	}
}

func TestAutomationManagementRoutes(t *testing.T) {
	app := newTestApp(t)
	var sent atomic.Int32
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"username":"akes_test_bot"}}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			sent.Add(1)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer bot.Close()
	app.Telegram, _ = gateway.NewTelegramGateway(gateway.TelegramConfig{
		BotToken: "mock", BaseURL: bot.URL, AllowLocalBaseURL: true,
	}, nil)
	app.Telegram.SetNotificationPairer(app.Scheduler.PairTelegram)
	app.Scheduler.ConfigureNotifications(app.Telegram.SendMessage, "")
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), u)
	sess, err := app.Web.Sessions().Create(ctx, u.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := app.Web.Handler()
	post := func(path string, values url.Values) *httptest.ResponseRecorder {
		values.Set("csrf_token", sess.CSRFToken)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	checkBot := post("/automations/telegram/bot", url.Values{"action": {"check"}})
	if checkBot.Code != http.StatusSeeOther || !strings.Contains(checkBot.Header().Get("Location"), "telegram=bot-checked") {
		t.Fatalf("expected successful Telegram connection check, got HTTP %d: %s", checkBot.Code, checkBot.Body.String())
	}
	configured, _, statusErr := automationBotSettingsStatus(ctx, app.Store)
	if statusErr != nil || configured {
		t.Fatalf("checking the active bot must not change saved token settings, configured=%v err=%v", configured, statusErr)
	}
	activeBot := app.Telegram
	app.Telegram = nil
	missingToken := post("/automations/telegram/bot", url.Values{"action": {"check"}})
	if missingToken.Code != http.StatusSeeOther || !strings.Contains(missingToken.Header().Get("Location"), "telegram=token-missing") {
		t.Fatalf("expected a clear missing-token status, got HTTP %d", missingToken.Code)
	}
	app.Telegram = activeBot
	nonce, ciphertext, err := app.Vault.Seal("mock-secret", automationBotSettingKey)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := json.Marshal(automationBotCredential{Nonce: nonce, Ciphertext: ciphertext, Username: "akes_test_bot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Store.DB().ExecContext(ctx, `INSERT INTO settings(key,value_json,updated_at) VALUES(?,?,?)`, automationBotSettingKey, string(saved), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	checkPage := httptest.NewRecorder()
	checkReq := httptest.NewRequest(http.MethodGet, "/automations?telegram=bot-checked&bot=akes_test_bot", nil)
	checkReq.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
	h.ServeHTTP(checkPage, checkReq)
	if checkPage.Code != http.StatusOK || !strings.Contains(checkPage.Body.String(), "Check passed: Telegram responded") || !strings.Contains(checkPage.Body.String(), "@akes_test_bot") || !strings.Contains(checkPage.Body.String(), "Saved token") || strings.Contains(checkPage.Body.String(), "mock-secret") {
		t.Fatalf("expected visible Telegram check result, got HTTP %d", checkPage.Code)
	}
	link := post("/automations/telegram/link", url.Values{})
	_, tail, found := strings.Cut(link.Body.String(), "https://t.me/akes_test_bot?start=")
	code, _, _ := strings.Cut(tail, "\"")
	if link.Code != http.StatusOK || !found || code == "" || link.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected private pairing link: status %d, found %v", link.Code, found)
	}
	if err := app.Telegram.HandleUpdate(ctx, gateway.TelegramUpdate{Message: &gateway.TelegramMessage{
		Chat: gateway.TelegramChat{ID: 7, Type: "private"}, Text: "/start " + code,
	}}); err != nil {
		t.Fatal(err)
	}
	if test := post("/automations/telegram/test", url.Values{}); test.Code != http.StatusSeeOther || sent.Load() != 2 {
		t.Fatalf("expected confirmation and test notifications, got HTTP %d and %d sends", test.Code, sent.Load())
	}
	created := post("/automations", url.Values{
		"name": {"daily check"}, "schedule_expr": {"@daily"}, "prompt": {"summarize changes"}, "kind": {"conversation"},
	})
	if created.Code != http.StatusSeeOther {
		t.Fatalf("create automation expected 303, got %d: %s", created.Code, created.Body.String())
	}
	jobs, err := app.Scheduler.List(ctx)
	if err != nil || len(jobs) != 1 || !jobs[0].Enabled {
		t.Fatalf("expected one enabled automation, got %+v err=%v", jobs, err)
	}
	if mode := post("/automations/"+jobs[0].ID+"/notifications", url.Values{"mode": {"summary"}}); mode.Code != http.StatusSeeOther {
		t.Fatalf("saving notification mode expected 303, got %d", mode.Code)
	}
	if got := post("/automations/"+jobs[0].ID+"/toggle", url.Values{}).Code; got != http.StatusSeeOther {
		t.Fatalf("toggle automation expected 303, got %d", got)
	}
	jobs, err = app.Scheduler.List(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Enabled {
		t.Fatalf("expected automation to be paused, got %+v err=%v", jobs, err)
	}
	if got := post("/automations/"+jobs[0].ID+"/delete", url.Values{}).Code; got != http.StatusSeeOther {
		t.Fatalf("delete automation expected 303, got %d", got)
	}
	jobs, err = app.Scheduler.List(ctx)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("expected automation deleted, got %+v err=%v", jobs, err)
	}
	bad := post("/automations", url.Values{"name": {"bad"}, "schedule_expr": {"99:99"}, "prompt": {"x"}})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid schedule expected 400, got %d", bad.Code)
	}
	if disconnect := post("/automations/telegram/disconnect", url.Values{}); disconnect.Code != http.StatusSeeOther || app.Scheduler.TelegramLinked(ctx) {
		t.Fatal("expected disconnected Telegram chat")
	}
}

func TestSpatialShellRendersEverySection(t *testing.T) {
	app := newTestApp(t)
	adminUser, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := app.Web.Sessions().Create(context.Background(), adminUser.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	userCtx := domain.WithUser(context.Background(), adminUser)
	if _, err := app.Projects.Register(userCtx, projects.RegisterInput{Name: "Local sample"}); err != nil {
		t.Fatalf("register local project: %v", err)
	}
	if _, err := app.Projects.Register(userCtx, projects.RegisterInput{Name: "GitHub sample", GitHubFullName: "owner/repo"}); err != nil {
		t.Fatalf("register GitHub project: %v", err)
	}
	h := app.Web.Handler()
	doGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
		req.AddCookie(&http.Cookie{Name: "akes_lang", Value: "en"})
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	for _, path := range []string{"/", "/projects", "/tasks", "/automations", "/memory", "/agents", "/settings", "/account", "/about", "/admin", "/onboarding?step=1"} {
		rr := doGet(path)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		for _, needle := range []string{`class="app-shell"`, `class="panel-mobile-nav"`, `id="akes-sidebar"`, `class="workspace-header"`, `id="akes-inspector"`} {
			if !strings.Contains(body, needle) {
				t.Fatalf("GET %s missing spatial shell marker %q", path, needle)
			}
		}
		if strings.Contains(body, `class="icon-rail"`) {
			t.Fatalf("GET %s must render one unified sidebar, not a separate icon rail", path)
		}
		if path == "/" || path == "/tasks" {
			for _, needle := range []string{`data-sidebar-list-view="chats"`, `data-sidebar-list-view="tasks"`, `data-sidebar-list-panel="chats"`, `data-sidebar-list-panel="tasks"`} {
				if !strings.Contains(body, needle) {
					t.Fatalf("GET %s missing chat/task sidebar control %q", path, needle)
				}
			}
		}
		if path == "/" {
			if strings.Count(body, `data-new-chat`) != 1 || !strings.Contains(body, `href="/" data-new-chat`) || strings.Contains(body, `class="new-chat-form"`) {
				t.Fatalf("GET / must expose exactly one primary New conversation action and no duplicate sidebar button")
			}
		}
		if path == "/projects" {
			for _, needle := range []string{`class="sidebar-project-group"`, `General`, `Other`, `Local sample`, `GitHub sample`, `owner/repo`} {
				if !strings.Contains(body, needle) {
					t.Fatalf("GET %s missing grouped project entry %q", path, needle)
				}
			}
		}
		if path == "/admin" && !strings.Contains(body, "Last successful scheduler poll") {
			t.Fatal("admin should show scheduler queue and poll information")
		}
		if strings.Contains(body, "/static/tokens.css") == false {
			t.Fatalf("GET %s must load the shared token layer", path)
		}
	}

	// Every non-chat section must expose a context panel and an inspector body.
	for _, path := range []string{"/projects", "/tasks", "/automations", "/memory", "/agents", "/settings", "/account", "/about", "/admin"} {
		body := doGet(path).Body.String()
		if !strings.Contains(body, `data-panel-body`) || !strings.Contains(body, `data-inspector-body`) {
			t.Fatalf("GET %s missing context panel or inspector body", path)
		}
	}
}
