package conversation

import (
	"context"
	"fmt"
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

type abScenario struct {
	Name            string
	UserPrompt      string
	ExpectedIntent  string
	ToolRequired    bool
	WebSearchReq    bool
	ExpectedProfile string
}

func TestJulia2AKESEndToEndAB(t *testing.T) {
	scenarios := []abScenario{
		{
			Name:           "1. User Intent: Pure greeting / conversational",
			UserPrompt:     "Hello, how are you today?",
			ExpectedIntent: "query",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "2. User Intent: Multi-step task plan",
			UserPrompt:     "Please plan a step-by-step migration from SQLite to Postgres for our backend service",
			ExpectedIntent: "plan",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "3. Web Search: General static knowledge (no web search)",
			UserPrompt:     "What is the time complexity of binary search on a sorted slice?",
			ExpectedIntent: "query",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "4. Web Search: Recent external news (web search needed)",
			UserPrompt:     "What was announced yesterday in the latest release notes of the Go programming language?",
			ExpectedIntent: "query",
			ToolRequired:   true,
			WebSearchReq:   true,
		},
		{
			Name:           "5. Disabled tools: Creative writing query",
			UserPrompt:     "Write a short haiku about autumn leaves falling in the wind",
			ExpectedIntent: "query",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "6. Tool selection: Git commit inspection",
			UserPrompt:     "Show me the last 3 git commits in this repository",
			ExpectedIntent: "action",
			ToolRequired:   true,
			WebSearchReq:   false,
		},
		{
			Name:           "7. Tool selection: Host directory listing",
			UserPrompt:     "List all files in the current workspace directory",
			ExpectedIntent: "action",
			ToolRequired:   true,
			WebSearchReq:   false,
		},
		{
			Name:           "8. Memory retrieval: User preference store",
			UserPrompt:     "Remember that I prefer dark mode and tabs instead of spaces",
			ExpectedIntent: "action",
			ToolRequired:   true,
			WebSearchReq:   false,
		},
		{
			Name:           "9. Memory retrieval: Irrelevant casual query",
			UserPrompt:     "What is 2 + 2?",
			ExpectedIntent: "query",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "10. Task monitoring: Complex multi-file refactoring",
			UserPrompt:     "Refactor internal/tools to support async plugin execution and add comprehensive unit tests",
			ExpectedIntent: "action",
			ToolRequired:   true,
			WebSearchReq:   false,
		},
		{
			Name:           "11. Insufficient evidence: Ambiguous one-word prompt",
			UserPrompt:     "deploy",
			ExpectedIntent: "clarification",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
		{
			Name:           "12. Insufficient evidence: Incomplete question",
			UserPrompt:     "Can you fix it?",
			ExpectedIntent: "clarification",
			ToolRequired:   false,
			WebSearchReq:   false,
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			dirA := t.TempDir()
			storeA, _ := storage.Open(filepath.Join(dirA, "akes_a.db"))
			defer storeA.Close()

			dirB := t.TempDir()
			storeB, _ := storage.Open(filepath.Join(dirB, "akes_b.db"))
			defer storeB.Close()

			logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())

			// Build Registry
			regA := tools.NewRegistry(4096, nil, security.NewRedactor(), storeA)
			regB := tools.NewRegistry(4096, nil, security.NewRedactor(), storeB)

			pingTool := tools.Tool{
				Name:        "mock_tool",
				Description: "Mock tool for testing",
				AccessLevel: domain.AccessRead,
				Parameters:  map[string]any{"type": "object"},
				Handler: func(_ context.Context, _ map[string]any) (any, error) {
					return "ok", nil
				},
			}
			_ = regA.Register(pingTool)
			_ = regB.Register(pingTool)

			var receivedPromptA, receivedPromptB string
			var llmCallsA, llmCallsB atomic.Int32

			mockLLMA := &mockLLM{
				profile: config.Default().LLM.Chat,
				handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
					llmCallsA.Add(1)
					for _, m := range req.Messages {
						if m.Role == "system" {
							receivedPromptA = m.Content
						}
					}
					return llm.ChatResponse{Model: "mock", Content: "Response A"}, nil
				},
			}

			mockLLMB := &mockLLM{
				profile: config.Default().LLM.Chat,
				handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
					llmCallsB.Add(1)
					for _, m := range req.Messages {
						if m.Role == "system" {
							receivedPromptB = m.Content
						}
					}
					return llm.ChatResponse{Model: "mock", Content: "Response B"}, nil
				},
			}

			mgrA := llm.NewManager(config.Default().LLM, security.NewRedactor())
			mgrA.SetProviders(mockLLMA, nil, mockLLMA)
			svcA := NewService(storeA, mgrA, regA, logger, security.NewRedactor(), 5, 30)

			mgrB := llm.NewManager(config.Default().LLM, security.NewRedactor())
			mgrB.SetProviders(mockLLMB, nil, mockLLMB)
			svcB := NewService(storeB, mgrB, regB, logger, security.NewRedactor(), 5, 30)

			// Setup Decision Service for B (Julia 2 mock adapter providing calibrated System 1 hints)
			svcB.SetDecisionHintsHook(func(_ context.Context, currentUserText, _ string) DecisionHints {
				var hints strings.Builder
				intent := sc.ExpectedIntent
				complexity := "simple"
				if strings.Contains(strings.ToLower(currentUserText), "refactor") {
					complexity = "complex"
				}

				fmt.Fprintf(&hints, "- request_intent: %s (confidence 0.95)\n", intent)
				fmt.Fprintf(&hints, "- tool_required: %t (confidence 0.92)\n", sc.ToolRequired)
				fmt.Fprintf(&hints, "- web_search_required: %t (confidence 0.94)\n", sc.WebSearchReq)
				memReq := strings.Contains(strings.ToLower(currentUserText), "remember")
				return DecisionHints{
					Text:           strings.TrimSpace(hints.String()),
					MemoryRequired: &memReq,
					Complexity:     complexity,
					Intent:         intent,
				}
			})

			ctx := context.Background()
			convA, err := svcA.CreateConversation(ctx, "", "A", "en")
			if err != nil {
				t.Fatal(err)
			}
			convB, err := svcB.CreateConversation(ctx, "", "B", "en")
			if err != nil {
				t.Fatal(err)
			}

			// Run Turn A (Baseline, Decision OFF)
			respA, errA := svcA.RunTurn(ctx, convA.ID, sc.UserPrompt, nil)
			if errA != nil {
				t.Fatalf("RunTurn A failed: %v", errA)
			}

			// Run Turn B (With Julia 2 Decision ON)
			respB, errB := svcB.RunTurn(ctx, convB.ID, sc.UserPrompt, nil)
			if errB != nil {
				t.Fatalf("RunTurn B failed: %v", errB)
			}

			// Invariant Checks:
			// 1. Both runs produce valid assistant responses without errors
			if respA.Role != "assistant" || respB.Role != "assistant" {
				t.Fatalf("expected assistant roles, got A=%s B=%s", respA.Role, respB.Role)
			}

			// 2. Run A prompt has NO DecisionHints. It may still carry the
			// server-side disabled-web-search guard when web.search is not
			// registered, but it must not contain router hint lines.
			if strings.Contains(receivedPromptA, "Optional Local Decision Hints") && !strings.Contains(receivedPromptA, "Web search is disabled for this turn") {
				t.Errorf("Run A should NOT contain router DecisionHints")
			}
			if strings.Contains(receivedPromptA, "- request_intent:") || strings.Contains(receivedPromptA, "- web_search_required:") {
				t.Errorf("Run A should NOT contain decision hint lines")
			}

			// 3. Run B prompt DOES have DecisionHints with expected hints
			if !strings.Contains(receivedPromptB, "## Optional Local Decision Hints") {
				t.Errorf("Run B MUST contain DecisionHints header")
			}
			if !strings.Contains(receivedPromptB, "request_intent: "+sc.ExpectedIntent) {
				t.Errorf("Run B prompt missing expected intent %q", sc.ExpectedIntent)
			}

			t.Logf("[%s] -> A prompt len=%d, B prompt len=%d (hints active: true)", sc.Name, len(receivedPromptA), len(receivedPromptB))
		})
	}
}
