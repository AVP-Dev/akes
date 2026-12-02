package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	contextbuilder "github.com/AVP-Dev/akes/internal/context"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestConversationSearchTool_UserScoped(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	mock := &mockLLM{
		profile: config.Default().LLM.Chat,
		handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
			return llm.ChatResponse{Model: "mock", Content: "noted"}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 4, 30)
	if err := RegisterTools(reg, svc); err != nil {
		t.Fatalf("register tools: %v", err)
	}

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Username: "u1", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctxU1, "", "Test", "en")
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}
	if _, err := svc.RunTurn(ctxU1, conv.ID, "unique_needle_alpha in conversation", nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	res := reg.Execute(ctxU1, "conversation.search", `{"query":"unique_needle_alpha"}`)
	if res.Error != "" {
		t.Fatalf("execute conversation.search: %s", res.Error)
	}
	var out struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	if out.Count != 1 {
		t.Fatalf("expected 1 hit for u1, got %d (%s)", out.Count, res.Output)
	}

	// Cross-user isolation: u2 must see 0 hits.
	ctxU2 := domain.WithUser(context.Background(), &domain.User{ID: "u2", Username: "u2", Role: domain.RoleUser})
	resU2 := reg.Execute(ctxU2, "conversation.search", `{"query":"unique_needle_alpha"}`)
	if resU2.Error != "" {
		t.Fatalf("execute conversation.search u2: %s", resU2.Error)
	}
	var outU2 struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(resU2.Output), &outU2); err != nil {
		t.Fatalf("unmarshal output u2: %v", err)
	}
	if outU2.Count != 0 {
		t.Fatalf("expected 0 hits for u2, got %d", outU2.Count)
	}

	// Owner can list and read conversations, including title/attachment lookup; u2 is isolated.
	resList := reg.Execute(ctxU1, "conversation.list", `{}`)
	if resList.Error != "" || !strings.Contains(resList.Output, conv.ID) {
		t.Fatalf("expected conv in conversation.list for u1, got err=%q out=%s", resList.Error, resList.Output)
	}
	resRead := reg.Execute(ctxU1, "conversation.read", `{"conversation_id":"`+conv.ID+`"}`)
	if resRead.Error != "" || !strings.Contains(resRead.Output, "unique_needle_alpha") {
		t.Fatalf("expected message content in conversation.read for u1, got err=%q out=%s", resRead.Error, resRead.Output)
	}
	resReadU2 := reg.Execute(ctxU2, "conversation.read", `{"conversation_id":"`+conv.ID+`"}`)
	if resReadU2.Error == "" {
		t.Fatalf("expected cross-user conversation.read to fail, got %s", resReadU2.Output)
	}
}

func TestPromptDiagnosticIsConversationOwnerScoped(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "prompt-diagnostic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	redactor := security.NewRedactor()
	logger, _ := observability.NewLogger("", 0, 0, redactor)
	svc := NewService(store, nil, nil, logger, redactor, 2, 30)
	u1 := domain.WithUser(context.Background(), &domain.User{ID: "diag-u1", Username: "u1", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(u1, "", "diagnostic", "en")
	if err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	svc.activeOwners[conv.ID] = "diag-u1"
	svc.mu.Unlock()
	svc.savePromptDiagnostic(conv.ID, config.Default().LLM.Chat, contextbuilder.BuildResult{Messages: []llm.Message{{Role: "user", Content: "safe context"}}}, nil)
	if _, err = svc.GetPromptDiagnostic(u1, conv.ID); err != nil {
		t.Fatalf("owner could not read own prompt diagnostic: %v", err)
	}
	u2 := domain.WithUser(context.Background(), &domain.User{ID: "diag-u2", Username: "u2", Role: domain.RoleUser})
	if _, err = svc.GetPromptDiagnostic(u2, conv.ID); err == nil {
		t.Fatal("another user could read the conversation prompt diagnostic")
	}
}

func TestConversationToolResultReturnsSavedOriginalOutput(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "tool-output.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := tools.NewRegistry(16*1024, nil, security.NewRedactor(), store)
	svc := NewService(store, nil, reg, nil, security.NewRedactor(), 3, 30)
	if err := RegisterTools(reg, svc); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "tool-output-user", Username: "u", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctx, "", "Tool output", "en")
	if err != nil {
		t.Fatal(err)
	}
	original := `{"url":"https://example.test/post-7","text":"This is the exact original body."}`
	if _, err := svc.AppendMessage(ctx, StoredMessage{Conversation: conv.ID, Role: "tool", ToolName: "web.fetch", ToolCallID: "call_7", Content: original}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"query": "post-7", "conversation_id": conv.ID})
	res := reg.Execute(ctx, "conversation.tool_result", string(args))
	if !res.OK {
		t.Fatalf("tool_result retrieval failed: %s", res.Error)
	}
	var out struct {
		Original string `json:"original_output"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatal(err)
	}
	if out.Original != original {
		t.Fatalf("original output changed: %q", out.Original)
	}
}

func TestConversationOverviewIncludesUnsummaryAndIsUserScoped(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "overview.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	mock := &mockLLM{profile: config.Default().LLM.Chat, handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) { return llm.ChatResponse{Content: "ok"}, nil }}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, logger, security.NewRedactor(), 2, 30)
	u1 := domain.WithUser(context.Background(), &domain.User{ID: "overview-u1", Username: "u1", Role: domain.RoleUser})
	u2 := domain.WithUser(context.Background(), &domain.User{ID: "overview-u2", Username: "u2", Role: domain.RoleUser})
	c, err := svc.CreateConversation(u1, "", "History marker title", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AppendMessage(u1, StoredMessage{Conversation: c.ID, Role: "user", Content: "Rare topic: cobalt observability"}); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AppendMessage(u1, StoredMessage{Conversation: c.ID, Role: "assistant", Content: "We discussed cobalt observability monitoring."}); err != nil {
		t.Fatal(err)
	}
	overview, err := svc.ConversationOverview(u1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(overview, "cobalt observability") {
		t.Fatalf("overview omitted original unsummarized history: %q", overview)
	}
	other, err := svc.ConversationOverview(u2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other, c.ID) || strings.Contains(other, "cobalt") {
		t.Fatalf("conversation leaked to another user: %q", other)
	}
}

func TestRunTurnAutomaticallyInjectsPriorHistoryWithoutTools(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "automatic-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	var system string
	mock := &mockLLM{profile: config.Default().LLM.Chat, handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		if len(req.Messages) > 0 {
			system = req.Messages[0].Content
		}
		return llm.ChatResponse{Model: "mock", Content: "recalled"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, logger, security.NewRedactor(), 2, 30)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "auto-history-user", Username: "u", Role: domain.RoleUser})
	old, err := svc.CreateConversation(ctx, "", "Old discussion", "en")
	if err != nil {
		t.Fatal(err)
	}
	source, err := svc.AppendMessage(ctx, StoredMessage{Conversation: old.ID, Role: "user", Content: "We planned a cobalt telemetry dashboard with weekly alert reviews."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AppendMessage(ctx, StoredMessage{Conversation: old.ID, Role: "assistant", Content: "The dashboard tracks service health and weekly alert reviews."}); err != nil {
		t.Fatal(err)
	}
	current, err := svc.CreateConversation(ctx, "", "Current discussion", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RunTurn(ctx, current.ID, "What was the cobalt telemetry dashboard plan?", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, source.ID) || !strings.Contains(system, "weekly alert reviews") {
		t.Fatalf("automatic retrieval did not inject source-linked prior history: %q", system)
	}
}

func TestRollbackInvalidatesConversationSummaryAndFTS(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "rollback-memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	mock := &mockLLM{profile: config.Default().LLM.Chat, handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) { return llm.ChatResponse{Content: "ok"}, nil }}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, logger, security.NewRedactor(), 2, 30)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "rollback-user", Username: "u", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctx, "", "Rollback", "en")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := svc.AppendMessage(ctx, StoredMessage{Conversation: conv.ID, Role: "user", Content: "unique rollback evidence"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveSummary(ctx, conv.ID, "This evidence was summarized", 1); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteMessagesFrom(ctx, conv.ID, msg.ID, true); err != nil {
		t.Fatal(err)
	}
	summary, err := svc.GetLatestSummary(ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary != "" {
		t.Fatalf("stale summary survived rollback: %q", summary)
	}
	hits, err := svc.SearchMessagesFTS(ctx, "rollback evidence", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("deleted message survived FTS rollback: %+v", hits)
	}
}

func TestSearchMessagesFTSHandlesRussianInflectionAndTypo(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "russian-fts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	mock := &mockLLM{profile: config.Default().LLM.Chat, handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) { return llm.ChatResponse{Content: "ok"}, nil }}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, logger, security.NewRedactor(), 2, 30)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "russian-fts-user", Username: "u", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctx, "", "RU search", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppendMessage(ctx, StoredMessage{Conversation: conv.ID, Role: "user", Content: "Обсуждали аутентификации пользователей и обновление сессий."}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"аутентификацию", "аутентифакации"} {
		hits, err := svc.SearchMessagesFTS(ctx, query, "", 5)
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		if len(hits) == 0 {
			t.Fatalf("Russian inflection/typo %q returned no history hit", query)
		}
	}
}

func TestListMessagesSinceAdvancesBeyond200MessageWindow(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "summary-watermark.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	mock := &mockLLM{profile: config.Default().LLM.Chat, handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) { return llm.ChatResponse{Content: "ok"}, nil }}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, logger, security.NewRedactor(), 2, 30)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "summary-watermark-user", Username: "u", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctx, "", "Long history", "en")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 205; i++ {
		if _, err := svc.AppendMessage(ctx, StoredMessage{Conversation: conv.ID, Role: "user", Content: "message"}); err != nil {
			t.Fatal(err)
		}
	}
	first, watermark, err := svc.listMessagesSince(ctx, conv.ID, 0, 200)
	if err != nil || len(first) != 200 || watermark <= 0 {
		t.Fatalf("first summary page: len=%d watermark=%d err=%v", len(first), watermark, err)
	}
	second, next, err := svc.listMessagesSince(ctx, conv.ID, watermark, 200)
	if err != nil || len(second) != 5 || next <= watermark {
		t.Fatalf("second summary page: len=%d watermark=%d err=%v", len(second), next, err)
	}
}

func TestConversationClarifyAndTodo(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 4, 30)
	if err := RegisterTools(reg, svc); err != nil {
		t.Fatalf("register tools: %v", err)
	}

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Username: "u1", Role: domain.RoleUser})
	conv, err := svc.CreateConversation(ctxU1, "", "Test", "en")
	if err != nil {
		t.Fatalf("create conv: %v", err)
	}

	cRes := reg.Execute(ctxU1, "conversation.clarify", `{"question":"Which DB?","options":["SQLite","Postgres"]}`)
	if cRes.Error != "" {
		t.Fatalf("clarify error: %s", cRes.Error)
	}

	tRes := reg.Execute(ctxU1, "conversation.todo_update", `{"conversation_id":"`+conv.ID+`","items":[{"title":"Step 1","status":"done"},{"title":"Step 2","status":"in_progress"}]}`)
	if tRes.Error != "" {
		t.Fatalf("todo_update error: %s", tRes.Error)
	}
	formatted := svc.FormatTodosForPrompt(ctxU1, conv.ID)
	if formatted == "" {
		t.Fatal("expected non-empty formatted todos")
	}

	if _, err := store.DB().Exec(`INSERT INTO projects(id, user_id, name, slug, local_path, default_branch, created_at, updated_at) VALUES ('proj_123', 'u1', 'Demo', 'demo', '/tmp/demo', 'main', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	bRes := reg.Execute(ctxU1, "conversation.bind_project", `{"conversation_id":"`+conv.ID+`","project_id":"proj_123"}`)
	if bRes.Error != "" {
		t.Fatalf("bind_project error: %s", bRes.Error)
	}
	updated, err := svc.GetConversation(ctxU1, conv.ID)
	if err != nil || updated.ProjectID != "proj_123" {
		t.Fatalf("expected project_id=proj_123, got %+v (err=%v)", updated, err)
	}
}
