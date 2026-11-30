package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providers"
)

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
