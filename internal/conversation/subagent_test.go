package conversation

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestRunReadOnlySubagent_InheritsFilterAndBlocksWrite(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	_ = reg.Register(tools.Tool{
		Name:        "fs.read",
		Description: "read",
		AccessLevel: domain.AccessRead,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler:     func(_ context.Context, _ map[string]any) (any, error) { return "ok", nil },
	})
	_ = reg.Register(tools.Tool{
		Name:        "task.create_draft",
		Description: "write",
		AccessLevel: domain.AccessPrepare,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler:     func(_ context.Context, _ map[string]any) (any, error) { return "should-not-run", nil },
	})

	mock := &mockLLM{
		profile: config.Default().LLM.Chat,
		handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
			for _, td := range req.Tools {
				if td.Function.Name == "task.create_draft" || td.Function.Name == "conversation.delegate_readonly" {
					t.Fatalf("forbidden tool %s exposed to read-only subagent", td.Function.Name)
				}
			}
			if step == 1 {
				return llm.ChatResponse{
					Model: "mock",
					ToolCalls: []llm.ToolCall{{
						ID:       "tc1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "task.create_draft", Arguments: `{}`},
					}},
				}, nil
			}
			return llm.ChatResponse{Model: "mock", Content: "Subagent summary complete"}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 5, 30)
	_ = RegisterSubagentTool(reg, svc)

	out, err := svc.RunReadOnlySubagent(context.Background(), "inspect codebase", "")
	if err != nil {
		t.Fatalf("RunReadOnlySubagent: %v", err)
	}
	if !strings.Contains(out, "Subagent summary complete") {
		t.Fatalf("unexpected subagent output: %q", out)
	}
}
