package conversation

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

type mockLLM struct {
	profile config.LLMProfile
	handler func(req llm.ChatRequest, step int) (llm.ChatResponse, error)
	calls   atomic.Int32
}

func (m *mockLLM) Profile() config.LLMProfile { return m.profile }

func (m *mockLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	step := int(m.calls.Add(1))
	return m.handler(req, step)
}

func (m *mockLLM) Stream(_ context.Context, req llm.ChatRequest, onDelta func(llm.StreamDelta)) (llm.ChatResponse, error) {
	step := int(m.calls.Add(1))
	res, err := m.handler(req, step)
	if err == nil && onDelta != nil && res.Content != "" {
		onDelta(llm.StreamDelta{Content: res.Content, FinishReason: res.FinishReason})
	}
	return res, err
}

func TestAgentLoopToolCallAndLoopGuard(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	_ = reg.Register(tools.Tool{
		Name:        "project.ping",
		Description: "ping",
		AccessLevel: domain.AccessRead,
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			"required":   []string{"msg"},
		},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			return "pong:" + args["msg"].(string), nil
		},
	})

	prof := config.Default().LLM.Chat
	mock := &mockLLM{
		profile: prof,
		handler: func(_ llm.ChatRequest, step int) (llm.ChatResponse, error) {
			if step == 1 {
				return llm.ChatResponse{
					Model: "mock",
					ToolCalls: []llm.ToolCall{{
						ID:       "tc_1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "project.ping", Arguments: `{"msg":"hello"}`},
					}},
				}, nil
			}
			return llm.ChatResponse{
				Model:   "mock",
				Content: "Verified pong:hello",
			}, nil
		},
	}

	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 5, 30)
	conv, err := svc.CreateConversation(context.Background(), "", "Test chat", "en")
	if err != nil {
		t.Fatal(err)
	}

	msg, err := svc.RunTurn(context.Background(), conv.ID, "Please ping", nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if msg.Content != "Verified pong:hello" {
		t.Fatalf("unexpected final response: %q", msg.Content)
	}

	// Verify FTS5 search over conversation history works (including multi-word non-adjacent query)
	found, err := svc.SearchMessagesFTS(context.Background(), "Verified pong", "", 10)
	if err != nil || len(found) == 0 {
		t.Fatalf("expected FTS5 message search hit, got %+v err=%v", found, err)
	}

	// Now test duplicate tool call loop guard
	mockRepeat := &mockLLM{
		profile: prof,
		handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
			return llm.ChatResponse{
				Model: "mock",
				ToolCalls: []llm.ToolCall{{
					ID:       "tc_rep",
					Type:     "function",
					Function: llm.FunctionCall{Name: "project.ping", Arguments: `{"msg":"same"}`},
				}},
			}, nil
		},
	}
	mgr.SetProviders(mockRepeat, nil, mockRepeat)
	msg2, err := svc.RunTurn(context.Background(), conv.ID, "Loop test", nil)
	if err != nil {
		t.Fatalf("RunTurn loop guard failed: %v", err)
	}
	if !strings.Contains(msg2.Content, "loop guard") {
		t.Fatalf("expected loop guard stop message, got %q", msg2.Content)
	}
}
