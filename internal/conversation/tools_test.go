package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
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
}
