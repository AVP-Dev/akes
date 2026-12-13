package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	contextbuilder "github.com/AVP-Dev/akes/internal/context"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/terminal"
	"github.com/AVP-Dev/akes/internal/tools"
)

type mockLLM struct {
	profile config.LLMProfile
	handler func(req llm.ChatRequest, step int) (llm.ChatResponse, error)
	calls   atomic.Int32
}

// systemPromptText concatenates all system messages. The prompt builder
// emits a byte-stable core plus a volatile per-turn block as two separate
// system messages; tests asserting on prompt content must see both.
func systemPromptText(msgs []llm.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		if m.Role == "system" {
			sb.WriteString(m.Content)
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func TestFileTaskEndToEndConversationPipelineUsesExplicitTaskGrant(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`INSERT INTO users(id,username,password_hash,created_at,updated_at) VALUES(?,?,?,?,?)`, "e2e-user", "file-e2e", "test-hash", now, now); err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry(16<<10, nil, security.NewRedactor(), store)
	for i := 0; i < 30; i++ {
		name := fmt.Sprintf("mcp.extra_%02d.search", i)
		if err := reg.Register(tools.Tool{Name: name, Description: strings.Repeat("unrelated integration tool schema ", 40), AccessLevel: domain.AccessRead, Parameters: map[string]any{"type": "object", "properties": map[string]any{}}, Handler: func(context.Context, map[string]any) (any, error) { return map[string]any{"ok": true}, nil }}); err != nil {
			t.Fatal(err)
		}
	}
	actions := terminal.NewActionStore(store.DB(), dir)
	guardCalls, stageCalls := atomic.Int32{}, atomic.Int32{}
	if err := terminal.RegisterConversationFileTools(reg, actions, func(ctx context.Context, state string) (terminal.FileScopeDecision, error) {
		if tools.TurnRequest(ctx) == "" || !strings.Contains(state, "Create a new temporary directory and five files with different content") {
			t.Fatalf("scope guard missed the original request: %q", state)
		}
		guardCalls.Add(1)
		return terminal.FileScopeDecision{Status: "uncertain", Choice: "uncertain", Confidence: .39, Threshold: .95, Provider: "test", Model: "clef-test"}, nil
	}); err != nil {
		t.Fatal(err)
	}

	profile := config.Default().LLM.Chat
	profile.SupportsTools = true
	var llmCalls atomic.Int32
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		step := int(llmCalls.Add(1))
		t.Logf("e2e provider call %d, tools=%d", step, len(req.Tools))
		for _, tool := range req.Tools {
			if !strings.HasPrefix(tool.Function.Name, "file.") {
				t.Fatalf("simple file workflow received unrelated tool schema %q", tool.Function.Name)
			}
		}
		if len(req.Tools) != 2 {
			t.Fatalf("expected only file.prepare and file.execute_workflow, got %d tool schemas", len(req.Tools))
		}
		for _, message := range req.Messages {
			if strings.Contains(message.Content, "UNRELATED_HISTORY_MARKER") {
				t.Fatal("self-contained file task received unrelated historical context")
			}
		}
		if step == 2 {
			foundWorkflow := false
			for _, tool := range req.Tools {
				if tool.Function.Name == "file.execute_workflow" {
					foundWorkflow = true
					break
				}
			}
			if !foundWorkflow {
				t.Fatal("authorized file workflow did not expose the grouped operation")
			}
		}
		if step == 1 && (len(req.Tools) == 0 || req.Tools[0].Function.Name != "file.prepare") {
			t.Fatalf("accepted tool routing result was not applied: first=%+v", req.Tools)
		}
		for _, tool := range req.Tools {
			if tool.Function.Name == "file.prepare" && !strings.Contains(tool.Function.Description, "server will choose a fresh temporary directory") {
				t.Fatal("file.prepare tool contract is stale")
			}
		}
		response := llm.ChatResponse{Model: "test-main-model", Usage: llm.Usage{PromptTokens: 100, CompletionTokens: 20}}
		switch step {
		case 1:
			response.ToolCalls = []llm.ToolCall{{ID: "prepare", Type: "function", Function: llm.FunctionCall{Name: "file.prepare", Arguments: `{"operations":["file.write","file.read","file.delete","file.list"],"reason":"Create and verify five temporary files, then remove them."}`}}}
		case 2:
			response.ToolCalls = []llm.ToolCall{{ID: "workflow", Type: "function", Function: llm.FunctionCall{Name: "file.execute_workflow", Arguments: `{"files":[{"path":"file-1.txt","content":"value-1"},{"path":"file-2.txt","content":"value-2"},{"path":"file-3.txt","content":"value-3"},{"path":"file-4.txt","content":"value-4"},{"path":"file-5.txt","content":"value-5"}]}`}}}
		default:
			response.Content = "All five files were checked, deleted, and the empty directory was verified."
		}
		return response, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 12, 30)
	defer svc.Shutdown(context.Background())
	svc.SetTerminalActionStore(actions)
	decisionCalls := atomic.Int32{}
	noToolsRequired := false
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		call := decisionCalls.Add(1)
		if call == 2 {
			return DecisionHints{Text: "- tool_required: false (confidence 0.99)", ToolRequired: &noToolsRequired}
		}
		return DecisionHints{Text: "execution_strategy=request_approval", ExecutionStrategy: "request_approval", RoutedTool: "file.prepare"}
	})
	svc.SetDecisionStageHook(func(context.Context, string, string, []string) DecisionHints {
		stageCalls.Add(1)
		return DecisionHints{}
	})
	userCtx := domain.WithUser(context.Background(), &domain.User{ID: "e2e-user", Username: "file-e2e", Role: domain.RoleAdmin})
	userCtx = WithPromptDiagnostics(userCtx)
	conv, err := svc.CreateConversation(userCtx, "", "File pipeline e2e", "en")
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateConversation(userCtx, "", "Unrelated history", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppendMessage(userCtx, StoredMessage{Conversation: other.ID, Role: "user", Content: strings.Repeat("UNRELATED_HISTORY_MARKER ", 200)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppendMessage(userCtx, StoredMessage{Conversation: other.ID, Role: "assistant", Content: "Unrelated historical answer."}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppendMessage(userCtx, StoredMessage{Conversation: conv.ID, Role: "assistant", Content: strings.Repeat("UNRELATED_HISTORY_MARKER ", 200)}); err != nil {
		t.Fatal(err)
	}
	eventCh, cancelEvents := svc.Subscribe(conv.ID)
	userRequest := "Create a new temporary directory and five files with different content. Verify each file's contents, then delete the files and ensure the directory is empty. I authorize necessary operations inside this directory until this task is complete. Do not change anything outside it."
	_, err = svc.RunTurn(userCtx, conv.ID, userRequest, nil)
	cancelEvents()
	if err != nil {
		t.Fatalf("initial turn: %v", err)
	}
	pending := actions.GetPendingForConversation("e2e-user", conv.ID)
	if len(pending) != 0 {
		t.Fatalf("explicitly authorized bounded task unexpectedly requested confirmation: %+v", pending)
	}
	approvalEvents := 0
	for event := range eventCh {
		if event.Type == "approval_required" && event.Approval != nil {
			approvalEvents++
		}
	}
	if approvalEvents != 0 {
		t.Fatalf("expected explicit task grant to continue without a card, got %d approval events", approvalEvents)
	}
	final, err := svc.ListMessages(userCtx, conv.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var finalMsg StoredMessage
	for _, message := range final {
		if message.Role == "assistant" && strings.Contains(message.Content, "empty directory was verified") {
			finalMsg = message
		}
	}
	if finalMsg.ID == "" {
		t.Fatalf("pipeline did not report verified completion: %+v", final)
	}
	promptDiag, err := svc.GetPromptDiagnostic(userCtx, conv.ID)
	if err != nil {
		t.Fatalf("get bounded prompt diagnostic: %v", err)
	}
	if promptDiag.EstimatedTokens >= 10000 || len(promptDiag.Tools) != 2 {
		t.Fatalf("simple file workflow did not reduce prompt scope: estimated_tokens=%d tools=%d", promptDiag.EstimatedTokens, len(promptDiag.Tools))
	}
	if llmCalls.Load() != 3 || guardCalls.Load() != 1 || decisionCalls.Load() != 1 || stageCalls.Load() != 2 {
		t.Fatalf("unexpected calls: LLM=%d guard=%d conversation_decisions=%d stage_decisions=%d", llmCalls.Load(), guardCalls.Load(), decisionCalls.Load(), stageCalls.Load())
	}
	var promptTokens, completionTokens int
	messages, err := svc.ListMessages(userCtx, conv.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	toolErrors, toolCalls := 0, 0
	for _, message := range messages {
		promptTokens += message.TokenInput
		completionTokens += message.TokenOutput
		if message.Role == "tool" && strings.HasPrefix(message.Content, "ERROR:") {
			toolErrors++
		}
		if message.Role == "tool" && message.ToolCallID != "" {
			toolCalls++
		}
	}
	if promptTokens != 300 || completionTokens != 60 || toolErrors != 0 || toolCalls != 2 {
		t.Fatalf("unexpected pipeline usage/errors: prompt=%d completion=%d tool_calls=%d tool_errors=%d", promptTokens, completionTokens, toolCalls, toolErrors)
	}
	var activeGrants int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM terminal_permission_grants WHERE user_id=? AND conversation_id=? AND revoked_at=''`, "e2e-user", conv.ID).Scan(&activeGrants); err != nil {
		t.Fatal(err)
	}
	if activeGrants != 0 {
		t.Fatalf("execution-scope grant was not revoked: %d active grants", activeGrants)
	}
}

func TestDecisionApprovalStrategyBlocksFileMutationWithoutScope(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	actions := terminal.NewActionStore(nil, dir)
	if err := terminal.RegisterConversationFileTools(reg, actions); err != nil {
		t.Fatal(err)
	}
	profile := config.Default().LLM.Chat
	profile.SupportsTools = true
	mock := &mockLLM{profile: profile, handler: func(_ llm.ChatRequest, step int) (llm.ChatResponse, error) {
		if step == 1 {
			return llm.ChatResponse{Model: "test", ToolCalls: []llm.ToolCall{{ID: "unscoped", Type: "function", Function: llm.FunctionCall{Name: "file.create", Arguments: `{"path":"blocked.txt","content":"no"}`}}}}, nil
		}
		return llm.ChatResponse{Model: "test", Content: "The operation was held for approval."}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 4, 30)
	defer svc.Shutdown(context.Background())
	svc.SetTerminalActionStore(actions)
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		return DecisionHints{ExecutionStrategy: "request_approval"}
	})
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "strategy-user", Username: "strategy", Role: domain.RoleAdmin})
	conv, err := svc.CreateConversation(ctx, "", "Strategy guard", "en")
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.RunTurn(ctx, conv.ID, "Create a file only after review", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatalf("unapproved file was created: %v", err)
	}
	messages, err := svc.ListMessages(ctx, conv.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		if message.Role == "tool" && strings.Contains(message.Content, "Decision Service recommends explicit approval") {
			found = true
		}
	}
	if !found {
		t.Fatal("accepted request_approval strategy was not applied to the file call")
	}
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
	prof.SupportsTools = true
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

	// A productive turn can exceed the old default of 15 iterations.
	longMock := &mockLLM{
		profile: prof,
		handler: func(_ llm.ChatRequest, step int) (llm.ChatResponse, error) {
			if step > 20 {
				return llm.ChatResponse{Model: "mock", Content: "Completed 20 reads"}, nil
			}
			return llm.ChatResponse{Model: "mock", ToolCalls: []llm.ToolCall{{
				ID:       fmt.Sprintf("tc_long_%d", step),
				Type:     "function",
				Function: llm.FunctionCall{Name: "project.ping", Arguments: fmt.Sprintf(`{"msg":"%d"}`, step)},
			}}}, nil
		},
	}
	mgr.SetProviders(longMock, nil, longMock)
	svc.maxIter = 0
	longConv, err := svc.CreateConversation(context.Background(), "", "Long turn", "en")
	if err != nil {
		t.Fatal(err)
	}
	longMsg, err := svc.RunTurn(context.Background(), longConv.ID, "Read 20 values", nil)
	if err != nil || longMsg.Content != "Completed 20 reads" {
		t.Fatalf("productive long turn failed: %q, %v", longMsg.Content, err)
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

func TestAgentLoopAppliesToolResultDecisionToNextIteration(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	if err := reg.Register(tools.Tool{Name: "project.ping", Description: "ping", AccessLevel: domain.AccessRead,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"msg": map[string]any{"type": "string"}}, "required": []string{"msg"}},
		Handler:    func(context.Context, map[string]any) (any, error) { return "pong", nil },
	}); err != nil {
		t.Fatal(err)
	}
	prof := config.Default().LLM.Chat
	prof.SupportsTools = true
	var secondPrompt string
	mock := &mockLLM{profile: prof, handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
		if step == 1 {
			return llm.ChatResponse{Model: "mock", ToolCalls: []llm.ToolCall{{ID: "tc_stage", Type: "function", Function: llm.FunctionCall{Name: "project.ping", Arguments: `{"msg":"hi"}`}}}}, nil
		}
		secondPrompt = systemPromptText(req.Messages)
		return llm.ChatResponse{Model: "mock", Content: "Done"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 4, 30)
	svc.SetDecisionStageHook(func(_ context.Context, stage, state string, profiles []string) DecisionHints {
		if stage != "tool_results" || !strings.Contains(state, "pong") {
			t.Fatalf("unexpected decision stage input: stage=%q state=%q", stage, state)
		}
		return DecisionHints{Text: "Latest tool-result strategy recommendation: verify_result"}
	})
	conv, err := svc.CreateConversation(context.Background(), "", "Tool result feedback", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "Ping and report", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(secondPrompt, "Latest tool-result strategy recommendation: verify_result") {
		t.Fatalf("tool-result decision was not applied to the next iteration prompt: %q", secondPrompt)
	}
}

func TestSystemPromptKeepsDiscussionSeparateFromTaskApproval(t *testing.T) {
	prompt := systemPromptForTurn("en", []llm.ToolDefinition{{Type: "function", Function: llm.FunctionSchema{Name: "host.diagnostics"}}}, true)
	for _, phrase := range []string{"Short follow-ups", "Current instructions override retrieved memory", "Keep ordinary discussion", "For a direct code implementation request, use the task workflow", "server may bind the current user request as one EXECUTE approval", "never set unisolated mode or publish", "Do not mention internal approval workflows"} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("system prompt is missing behavior rule %q", phrase)
		}
	}
	if strings.Contains(prompt, "requires explicit user approval via task.create_draft") {
		t.Fatal("system prompt still directs ordinary code discussion into task approval")
	}
}

func TestSystemPromptUsesHostVolumesForExternalDriveRequests(t *testing.T) {
	defs := []llm.ToolDefinition{{Type: "function", Function: llm.FunctionSchema{Name: "host.volumes"}}}
	prompt := systemPromptForTurn("en", defs, false)
	for _, phrase := range []string{"call host.volumes once", "if multiple match, ask which one", "revalidates the live mount", "server-side drives"} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("host-volume safety instruction missing %q", phrase)
		}
	}
}

func TestSystemPromptRequiresEvidenceForServerAndGitHubDiagnostics(t *testing.T) {
	prompt := systemPromptForTurn("en", []llm.ToolDefinition{{Type: "function", Function: llm.FunctionSchema{Name: "host.diagnostics"}}}, true)
	for _, phrase := range []string{"call host.diagnostics once", "never infer healthy metrics from missing results", "load_average is system load", "not CPU utilization percent", "service reports only the AKES user unit", "root/data disk scopes can be the same filesystem", "tail_truncated=true", "error_count=0 does not establish", "/healthz plus SQLite integrity checks do not prove every subsystem is healthy", "separate observed facts from inference", "GET requests read public data", "say so plainly instead of guessing"} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("system prompt is missing diagnostic rule %q", phrase)
		}
	}
}

func TestHistorySearchUsesOnlyImmediatelyPrecedingTurnForShortFollowups(t *testing.T) {
	prior := []StoredMessage{
		{ID: "old-user", Role: "user", Content: "An unrelated older topic about weather"},
		{ID: "old-assistant", Role: "assistant", Content: "Old answer"},
		{ID: "last-user", Role: "user", Content: "How many Bobruisk rows are visible?"},
		{ID: "current", Role: "user", Content: "4?"},
	}
	if got, want := historySearchQuery("4?", "current", prior), "4? How many Bobruisk rows are visible?"; got != want {
		t.Fatalf("short follow-up query = %q, want %q", got, want)
	}
	long := "Please inspect the registered architecture carefully"
	if got := historySearchQuery(long, "current", prior); got != long {
		t.Fatalf("standalone query was contaminated by previous turns: %q", got)
	}
}

func TestPromptDiagnosticRedactsSecretsAndImagePayload(t *testing.T) {
	redactor := security.NewRedactor()
	svc := &Service{redactor: redactor, activeOwners: map[string]string{"c1": "u1"}, lastPromptDiagnostics: map[string]PromptDiagnostic{}}
	profile := config.Default().LLM.Chat
	profile.ModelID = "test-model"
	profile.UseTemperature = true
	secret := "nvapi-0123456789abcdef"
	svc.savePromptDiagnostic("c1", profile, contextbuilder.BuildResult{EstimatedTokens: 17, Messages: []llm.Message{
		{Role: "system", Content: "api_key=" + secret},
		{Role: "user", Parts: []llm.ContentPart{{Type: "text", Text: "Read this image"}, {Type: "image_url", ImageURL: &llm.ImageURL{URL: "data:image/png;base64,private-payload"}}}},
	}}, nil)
	d := svc.lastPromptDiagnostics["c1"]
	if d.owner != "u1" || d.Model != "test-model" || d.MaxOutputTokens != profile.MaxOutputTokens || d.Temperature == nil || d.EstimatedTokens != 17 {
		t.Fatalf("unexpected diagnostic metadata: %+v", d)
	}
	if strings.Contains(d.Messages[0].Content, secret) || !strings.Contains(d.Messages[0].Content, "[REDACTED]") {
		t.Fatalf("diagnostic did not redact secret: %q", d.Messages[0].Content)
	}
	if got := d.Messages[1].Parts[1].ImageURL.URL; got != "[image omitted]" {
		t.Fatalf("image payload was retained in diagnostic: %q", got)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Read this image") || !strings.Contains(string(raw), "[image omitted]") || strings.Contains(string(raw), "private-payload") {
		t.Fatalf("serialized diagnostic lost safe parts or retained image data: %s", raw)
	}
}

type mockMemHook struct {
	retrieved atomic.Bool
	proposals atomic.Int32
}

func (m *mockMemHook) LoadUserPreferences(_ context.Context) ([]contextbuilder.MemorySnippet, error) {
	return []contextbuilder.MemorySnippet{{Title: "Pref", Content: "Dark mode"}}, nil
}

func (m *mockMemHook) RetrieveRelevant(_ context.Context, _, _ string, _ int) ([]contextbuilder.MemorySnippet, error) {
	m.retrieved.Store(true)
	return []contextbuilder.MemorySnippet{{Title: "Fact", Content: "AKES is Go"}}, nil
}

func (m *mockMemHook) ProposeFromTurn(_ context.Context, _, _, _, _ string) {
	m.proposals.Add(1)
}

func TestDecisionHintsCleanInputAndFailOpenMemory(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	_ = reg.Register(tools.Tool{
		Name:        "project.build",
		Description: "Run full compile and link pipeline",
		AccessLevel: domain.AccessRead,
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return "ok", nil
		},
	})

	mock := &mockLLM{
		profile: config.Default().LLM.Chat,
		handler: func(_ llm.ChatRequest, _ int) (llm.ChatResponse, error) {
			return llm.ChatResponse{Model: "mock", Content: "Paris"}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 5, 30)
	mem := &mockMemHook{}
	svc.SetHooks(mem, nil)

	var capturedUserText string
	f := false
	svc.SetDecisionHintsHook(func(_ context.Context, currentUserText, _ string) DecisionHints {
		capturedUserText = currentUserText
		// Return negative memory requirement to test fail-open invariant
		return DecisionHints{
			Text:           "- request_intent: discuss (0.90)",
			MemoryRequired: &f,
		}
	})

	conv, err := svc.CreateConversation(context.Background(), "", "Capitals", "en")
	if err != nil {
		t.Fatal(err)
	}

	userMsg := "What is the capital of France?"
	_, err = svc.RunTurn(context.Background(), conv.ID, userMsg, nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	// Invariant 1: Decision input is clean user text, NOT polluted with tool schemas
	if strings.Contains(capturedUserText, "Available tools/capabilities:") || strings.Contains(capturedUserText, "project.build") {
		t.Fatalf("decision input was polluted with tool schemas: %q", capturedUserText)
	}
	if capturedUserText != userMsg {
		t.Fatalf("expected decision input %q, got %q", userMsg, capturedUserText)
	}

	// Invariant 2: Memory retrieval is fail-open and NOT suppressed by MemoryRequired=false
	if !mem.retrieved.Load() {
		t.Fatal("memory retrieval was suppressed by decision hint; expected fail-open retrieval")
	}
}

func TestToLLMMessagesSanitizesOrphanedToolMessages(t *testing.T) {
	stored := []StoredMessage{
		{ID: "m1", Role: "user", Content: "Clean server"},
		{ID: "m2", Role: "assistant", Content: "Pending approval", ToolCalls: []llm.ToolCall{
			{ID: "tc_ok", Type: "function", Function: llm.FunctionCall{Name: "terminal_request", Arguments: "{}"}},
		}},
		{ID: "m3", Role: "tool", ToolCallID: "tc_ok", ToolName: "terminal_request", Content: `{"status":"awaiting_user_approval"}`},
		{ID: "m4", Role: "assistant", Content: "Waiting for confirmation"},
		// Orphaned tool records without tool_call_id (e.g. out-of-band UI approve/reject)
		{ID: "m5", Role: "tool", ToolName: "terminal_request", Content: "Action 1 approved"},
		{ID: "m6", Role: "tool", ToolName: "terminal_request", Content: "Action 2 approved"},
	}

	got := toLLMMessages(stored, "", nil)
	if len(got) != 5 {
		t.Fatalf("expected 5 sanitized messages (merged orphaned tools), got %d: %+v", len(got), got)
	}
	if got[2].Role != "tool" || got[2].ToolCallID != "tc_ok" {
		t.Fatalf("expected valid tool response preserved at index 2, got %+v", got[2])
	}
	if got[4].Role != "user" || got[4].ToolCallID != "" {
		t.Fatalf("expected orphaned tool results converted to user context message, got %+v", got[4])
	}
	if !strings.Contains(got[4].Content, "Action 1 approved") || !strings.Contains(got[4].Content, "Action 2 approved") {
		t.Fatalf("expected both orphaned tool outputs merged, got %q", got[4].Content)
	}
}

func TestRunContinuationTurnDoesNotPersistUserMessage(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)

	var seenMsgs []llm.Message
	mock := &mockLLM{
		profile: config.Default().LLM.Chat,
		handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
			seenMsgs = append([]llm.Message(nil), req.Messages...)
			return llm.ChatResponse{Model: "mock", Content: "Cleanup finished successfully."}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 5, 30)
	conv, err := svc.CreateConversation(context.Background(), "", "Cleanup", "ru")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "user", Content: "приступай"})
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "assistant", Content: "Отправлено на подтверждение"})
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "tool", ToolName: "terminal_request", Content: "Action approved. Exit 0."})

	msg, err := svc.RunContinuationTurn(context.Background(), conv.ID)
	if err != nil {
		t.Fatalf("RunContinuationTurn failed: %v", err)
	}
	if msg.Content != "Cleanup finished successfully." {
		t.Fatalf("unexpected continuation reply: %q", msg.Content)
	}

	// Verify NO synthetic user message was persisted.
	all, err := svc.ListMessages(context.Background(), conv.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	userCount := 0
	for _, m := range all {
		if m.Role == "user" {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("expected exactly 1 user message in history (no synthetic approval message), got %d", userCount)
	}

	// Verify LLM payload never contained an orphaned role=tool message.
	for _, m := range seenMsgs {
		if m.Role == "tool" && m.ToolCallID == "" {
			t.Fatalf("LLM request contained orphaned tool message without tool_call_id: %+v", m)
		}
	}
	if last := seenMsgs[len(seenMsgs)-1]; last.Role != "user" {
		t.Fatalf("expected LLM conversation to end with valid user message, got %+v", seenMsgs)
	}
}

func TestSupersededTurnDoesNotPolluteActiveStreamEvents(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, security.NewRedactor(), 5, 30)
	convID := "conv_race"
	svc.mu.Lock()
	svc.activeRuns[convID] = func() {}
	svc.activeIDs[convID] = "run_new"
	svc.activeEvents[convID] = nil
	svc.mu.Unlock()

	_, ch, unsub := svc.SubscribeWithReplay(convID)
	defer unsub()

	// Superseded run_old tries to emit an error event; must be ignored completely.
	svc.emitForRun(convID, "run_old", StreamEvent{Type: "error", Error: "Post https://example/v1/chat/completions: context canceled"})

	select {
	case ev := <-ch:
		t.Fatalf("superseded run polluted active subscriber with event: %+v", ev)
	default:
	}

	svc.mu.Lock()
	bufLen := len(svc.activeEvents[convID])
	svc.mu.Unlock()
	if bufLen != 0 {
		t.Fatalf("expected 0 buffered events from superseded run, got %d", bufLen)
	}

	// Active run_new emits done; must arrive normally.
	svc.emitForRun(convID, "run_new", StreamEvent{Type: "done", Content: "ok"})
	select {
	case ev := <-ch:
		if ev.Type != "done" || ev.Content != "ok" {
			t.Fatalf("unexpected active event: %+v", ev)
		}
	default:
		t.Fatal("expected done event from active run")
	}
}

func TestApprovalEventOrderingAndDecisionDiagnostics(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger, _ := observability.NewLogger("", 0, 0, security.NewRedactor())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	_ = reg.Register(tools.Tool{
		Name:        "terminal_request",
		Description: "mock terminal_request",
		AccessLevel: domain.AccessPrepare,
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"command": map[string]any{"type": "string"}},
		},
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{
				"status":                "awaiting_user_approval",
				"action_id":             "hact_order_1",
				"command":               "docker stop old-web",
				"risk":                  "high",
				"risks":                 "Stops container",
				"reason":                "Cleanup old-web",
				"scope_summary":         "Docker container stop/remove operations",
				"allow_always_eligible": true,
			}, nil
		},
	})

	prof := config.Default().LLM.Chat
	prof.SupportsTools = true
	mock := &mockLLM{
		profile: prof,
		handler: func(_ llm.ChatRequest, step int) (llm.ChatResponse, error) {
			if step == 1 {
				return llm.ChatResponse{
					Model: "mock",
					ToolCalls: []llm.ToolCall{{
						ID:       "tc_req_1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "terminal_request", Arguments: `{"command":"docker stop old-web"}`},
					}},
				}, nil
			}
			return llm.ChatResponse{
				Model:   "mock",
				Content: "I need your approval to stop old-web.",
			}, nil
		},
	}

	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)

	svc := NewService(store, mgr, reg, logger, security.NewRedactor(), 5, 30)
	svc.SetDecisionContextHook(func(_ context.Context, _ DecisionContext) DecisionHints {
		return DecisionHints{
			Text: "- request_intent: execute (confidence 0.91)",
			Diagnostics: &DecisionDiagnostics{
				Provider:       "cloud",
				Model:          "@cf/cloudflare/clef-flash",
				RouterMode:     "cloud_first",
				TotalLatencyMS: 42,
				Profiles: []DecisionProfileDiag{{
					Profile:    "request_intent",
					Result:     "execute",
					Confidence: 0.91,
					Status:     "ok",
					Applied:    true,
					LatencyMS:  42,
				}},
			},
		}
	})

	actx := domain.WithUser(context.Background(), &domain.User{ID: "order-admin", Role: domain.RoleAdmin})
	conv, err := svc.CreateConversation(actx, "", "Order test", "en")
	if err != nil {
		t.Fatal(err)
	}

	_, ch, unsub := svc.SubscribeWithReplay(conv.ID)
	defer unsub()

	if _, err := svc.RunTurn(actx, conv.ID, "Stop old-web", nil); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	var events []string
	var deltaIdx, apprIdx, doneIdx, diagIdx int = -1, -1, -1, -1
	for i := 0; i < 32; i++ {
		select {
		case ev := <-ch:
			events = append(events, ev.Type)
			switch ev.Type {
			case "decision_diag":
				if diagIdx == -1 {
					diagIdx = len(events) - 1
				}
			case "delta":
				if deltaIdx == -1 {
					deltaIdx = len(events) - 1
				}
			case "approval_required":
				if apprIdx == -1 {
					apprIdx = len(events) - 1
				}
			case "done":
				if doneIdx == -1 {
					doneIdx = len(events) - 1
				}
			}
		default:
			i = 32
		}
	}
	if diagIdx < 0 {
		t.Fatalf("expected decision_diag event, got events=%v", events)
	}
	if deltaIdx < 0 || apprIdx < 0 || doneIdx < 0 {
		t.Fatalf("expected delta, approval_required, and done events, got %v", events)
	}
	if !(deltaIdx < apprIdx && apprIdx < doneIdx) {
		t.Fatalf("expected delta (%d) < approval_required (%d) < done (%d), events=%v", deltaIdx, apprIdx, doneIdx, events)
	}
}

func TestScriptOrFileRequestRetainsToolsDespiteToolRequiredFalse(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	reg := tools.NewRegistry(32*1024, nil, security.NewRedactor(), store)
	if err := reg.Register(tools.Tool{
		Name:        "workspace_create",
		Description: "create workspace",
		AccessLevel: domain.AccessPrepare,
		Parameters:  map[string]any{"type": "object"},
		Handler:     func(context.Context, map[string]any) (any, error) { return map[string]any{"ok": true}, nil },
	}); err != nil {
		t.Fatal(err)
	}

	var seenToolCount int
	var seenSystem string
	prof := config.Default().LLM.Chat
	prof.SupportsTools = true
	mock := &mockLLM{
		profile: prof,
		handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
			seenToolCount = len(req.Tools)
			seenSystem = systemPromptText(req.Messages)
			return llm.ChatResponse{Model: "mock", Content: "Checked."}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())

	noTools := false
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		return DecisionHints{
			Intent:       "execute",
			Text:         "- tool_required: false (confidence 0.96)",
			ToolRequired: &noTools,
		}
	})

	conv, err := svc.CreateConversation(context.Background(), "", "Script test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "напиши скрипт проверь ещё раз файл", nil); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if seenToolCount == 0 {
		t.Fatalf("expected tools to remain available on script/file request even when tool_required=false")
	}
	if !strings.Contains(seenSystem, "truncated=true") || !strings.Contains(seenSystem, "inputs/") {
		t.Fatalf("expected system prompt to mention truncated=true and inputs/ guidance, got: %s", seenSystem)
	}
}

func TestWebSearchRequiredRetainsOnlyWebToolsDespiteToolRequiredFalse(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := tools.NewRegistry(32*1024, nil, security.NewRedactor(), store)
	for _, name := range []string{"web.search", "web.fetch", "project.ping"} {
		name := name
		if err := reg.Register(tools.Tool{Name: name, Description: name, AccessLevel: domain.AccessRead, Parameters: map[string]any{"type": "object"}, Handler: func(context.Context, map[string]any) (any, error) { return "ok", nil }}); err != nil {
			t.Fatal(err)
		}
	}
	profile := config.Default().LLM.Chat
	profile.SupportsTools = true
	var gotTools []llm.ToolDefinition
	var gotSystem string
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		gotTools = req.Tools
		for _, msg := range req.Messages {
			if msg.Role == "system" {
				gotSystem = msg.Content
			}
		}
		return llm.ChatResponse{Model: "mock", Content: "Verified."}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	noTools, webRequired := false, true
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		return DecisionHints{ToolRequired: &noTools, WebSearchRequired: &webRequired}
	})
	conv, err := svc.CreateConversation(context.Background(), "", "Web search test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "Какие актуальные новости сегодня?", nil); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if len(gotTools) != 2 || gotTools[0].Function.Name == "project.ping" || gotTools[1].Function.Name == "project.ping" {
		t.Fatalf("expected only web tools when web search is required, got %+v", gotTools)
	}
	if !strings.Contains(gotSystem, "use web.search") {
		t.Fatalf("expected explicit web search instruction in system prompt, got %q", gotSystem)
	}

	webRequired = false
	plainConv, err := svc.CreateConversation(context.Background(), "", "Web availability test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), plainConv.ID, "Расскажи о проекте", nil); err != nil {
		t.Fatalf("RunTurn with advisory negative web hint failed: %v", err)
	}
	if len(gotTools) != 0 {
		t.Fatalf("negative tool_required hint should omit tool schemas absent a positive route, got %+v", gotTools)
	}
}

func TestGuardErrorDoesNotPersistPartialOrExtractMemory(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	profile.SupportsStream = true
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "safe prefix <|unknown_proto|> leaked"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Guard error test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	final, err := svc.RunTurn(context.Background(), conv.ID, "test", nil)
	if err == nil {
		t.Fatalf("expected Guard error, got final=%+v", final)
	}
	msgs, err := svc.ListMessages(context.Background(), conv.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "unknown_proto") {
			t.Fatalf("invalid marker persisted in history: %q", m.Content)
		}
	}
}

func TestBufferLimitRejectsOversizedResponse(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	profile.SupportsStream = true
	big := strings.Repeat("a", 256*1024+10)
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: big}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Buffer limit test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.RunTurn(context.Background(), conv.ID, "test", nil)
	if err == nil {
		t.Fatal("expected buffer limit error")
	}
	msgs, err := svc.ListMessages(context.Background(), conv.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if len(m.Content) > 256*1024 {
			t.Fatalf("oversized response persisted: %d bytes", len(m.Content))
		}
	}
}

func TestGuardErrorDoesNotCallMemoryExtraction(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	memProfile := profile
	memProfile.ModelID = "memory-model"
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "safe <|unknown_proto|> leaked"}, nil
	}}
	memMock := &mockLLM{profile: memProfile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "memory-model"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, memMock)
	mem := &mockMemHook{}
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	svc.SetHooks(mem, nil)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Guard memory test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.RunTurn(context.Background(), conv.ID, "test", nil)
	if err == nil {
		t.Fatal("expected Guard error")
	}
	time.Sleep(200 * time.Millisecond)
	if mem.proposals.Load() != 0 {
		t.Fatalf("expected 0 memory proposals after Guard error, got %d", mem.proposals.Load())
	}
}

func TestFinalResponseCallsMemoryExtractionOnce(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	memProfile := profile
	memProfile.ModelID = "memory-model"
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "final answer"}, nil
	}}
	memMock := &mockLLM{profile: memProfile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "memory-model"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, memMock)
	mem := &mockMemHook{}
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	svc.SetHooks(mem, nil)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Memory final test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if mem.proposals.Load() != 1 {
		t.Fatalf("expected 1 memory proposal, got %d", mem.proposals.Load())
	}
	msgs, err := svc.ListMessages(context.Background(), conv.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	assistantCount := 0
	for _, m := range msgs {
		if m.Role == "assistant" {
			assistantCount++
		}
	}
	if assistantCount != 1 {
		t.Fatalf("expected exactly one assistant message, got %d", assistantCount)
	}
}

func TestPartialResponseDoesNotCallMemoryExtraction(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	profile.SupportsStream = true
	memProfile := profile
	memProfile.ModelID = "memory-model"
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "partial answer"}, errors.New("provider interrupted")
	}}
	memMock := &mockLLM{profile: memProfile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "memory-model"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, memMock)
	mem := &mockMemHook{}
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	svc.SetHooks(mem, nil)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Memory partial test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.RunTurn(context.Background(), conv.ID, "test", nil)
	time.Sleep(200 * time.Millisecond)
	if mem.proposals.Load() != 0 {
		t.Fatalf("expected 0 memory proposals for partial, got %d", mem.proposals.Load())
	}
}

func TestSubscribeWithReplayRestoresSavedResult(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "saved answer"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, nil)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Replay test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	replay, _, _, _, unsub := svc.SubscribeCursor(conv.ID, 0)
	defer unsub()
	found := false
	for _, ev := range replay {
		if ev.Type == "done" && strings.Contains(ev.Content, "saved answer") {
			found = true
		}
	}
	if !found {
		msgs, _ := svc.ListMessages(context.Background(), conv.ID, 20)
		for _, m := range msgs {
			if m.Role == "assistant" && strings.Contains(m.Content, "saved answer") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("saved result not restored via replay/history")
	}
}

func TestListMessagesRestoresSavedResultAfterDisconnect(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "persisted answer"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, nil)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "ListMessages recovery test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), conv.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	msgs, err := svc.ListMessages(context.Background(), conv.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if m.Role == "assistant" && strings.Contains(m.Content, "persisted answer") {
			found = true
		}
	}
	if !found {
		t.Fatal("saved result not found via ListMessages")
	}
}

func TestEmptyModelResponseProducesVisibleFallback(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	mock := &mockLLM{profile: profile, handler: func(llm.ChatRequest, int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Reasoning: "reasoning without a final answer"}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Empty response test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	var sawDelta bool
	stream, unsubscribe := svc.Subscribe(conv.ID)
	defer unsubscribe()
	final, err := svc.RunTurn(context.Background(), conv.ID, "Как подключить локальную модель?", nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	for {
		select {
		case event := <-stream:
			if event.Type == "delta" && strings.Contains(event.Content, "завершила запрос без текста") {
				sawDelta = true
			}
		default:
			goto streamDrained
		}
	}
streamDrained:
	if !strings.Contains(final.Content, "завершила запрос без текста") || strings.Contains(final.Content, "<think>") || !sawDelta {
		t.Fatalf("expected visible fallback in persisted response and stream, got final=%q delta=%v", final.Content, sawDelta)
	}
}

func TestEmptyStreamingResponseRetriesAndReturnsAnswer(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := config.Default().LLM.Chat
	profile.SupportsStream = true
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
		if step == 1 {
			return llm.ChatResponse{Model: "mock"}, nil
		}
		if step != 2 || len(req.Messages) == 0 || !strings.Contains(systemPromptText(req.Messages), "previous generation completed without a user-facing answer") {
			t.Fatalf("expected one instructed non-stream retry, step=%d messages=%+v", step, req.Messages)
		}
		return llm.ChatResponse{Model: "mock", Content: "Локальную модель можно подключить через раздел «Модели и провайдеры»."}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	conv, err := svc.CreateConversation(context.Background(), "", "Empty retry test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	final, err := svc.RunTurn(context.Background(), conv.ID, "Как подключить локальную модель?", nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if !strings.Contains(final.Content, "Модели и провайдеры") || strings.Contains(final.Content, "завершила запрос без текста") {
		t.Fatalf("expected retried answer rather than empty-response fallback, got %q", final.Content)
	}
}

func TestWeatherRequestRunsEnabledWebSearchForModelWithoutToolCalling(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := tools.NewRegistry(32*1024, nil, security.NewRedactor(), store)
	searches := atomic.Int32{}
	if err := reg.Register(tools.Tool{
		Name:        "web.search",
		Description: "search public web",
		AccessLevel: domain.AccessRead,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string"},
				"limit": map[string]any{"type": "integer"},
			},
			"required": []string{"query"},
		},
		Handler: func(_ context.Context, args map[string]any) (any, error) {
			searches.Add(1)
			if !strings.Contains(args["query"].(string), "Осиповичах") {
				t.Fatalf("unexpected web search query: %+v", args)
			}
			return map[string]any{"results": []map[string]string{{"title": "Погода в Осиповичах", "url": "https://weather.example/osipovichi", "snippet": "Сейчас 18 °C"}}}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	profile := config.Default().LLM.Chat
	profile.SupportsTools = false
	var lastSystem string
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		if len(req.Tools) != 0 {
			t.Fatalf("model without tool support unexpectedly received tools: %+v", req.Tools)
		}
		combinedSystem := systemPromptText(req.Messages)
		lastSystem = combinedSystem
		if strings.Contains(combinedSystem, "Сейчас 18 °C") && strings.Contains(combinedSystem, "weather.example/osipovichi") {
			return llm.ChatResponse{Model: "mock", Content: "По результатам поиска сейчас в Осиповичах 18 °C (https://weather.example/osipovichi)."}, nil
		}
		return llm.ChatResponse{Model: "mock", Content: "Не удалось получить данные о погоде."}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())
	webEnabled := true
	svc.SetToolFilter(func(_ context.Context, defs []llm.ToolDefinition) []llm.ToolDefinition {
		if !webEnabled {
			return nil
		}
		return defs
	})
	noTools, webRequired := false, true
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		return DecisionHints{ToolRequired: &noTools, WebSearchRequired: &webRequired}
	})
	conv, err := svc.CreateConversation(context.Background(), "", "Weather search test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	final, err := svc.RunTurn(context.Background(), conv.ID, "Погода в Осиповичах", nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if searches.Load() != 1 || !strings.Contains(final.Content, "18 °C") {
		t.Fatalf("expected automatic web search and sourced answer, searches=%d final=%q", searches.Load(), final.Content)
	}
	webEnabled = false
	disabledConv, err := svc.CreateConversation(context.Background(), "", "Disabled weather search test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunTurn(context.Background(), disabledConv.ID, "Погода в Осиповичах", nil); err != nil {
		t.Fatalf("RunTurn with web disabled failed: %v", err)
	}
	if searches.Load() != 1 {
		t.Fatalf("server-side search bypassed the user's disabled web setting: searches=%d", searches.Load())
	}
	if !strings.Contains(lastSystem, "Web search is disabled for this turn") || !strings.Contains(lastSystem, "do not invent specific values") {
		t.Fatalf("expected disabled-web-search instruction in prompt, got: %s", lastSystem)
	}
	if strings.Contains(lastSystem, "Сейчас 18 °C") {
		t.Fatalf("disabled web search must not inject weather evidence: %s", lastSystem)
	}
}

func TestRecallPromptRetainsRecallToolsAndStripsToolRequiredFalse(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := tools.NewRegistry(32*1024, nil, security.NewRedactor(), store)
	for _, name := range []string{"memory.search", "conversation.search", "conversation.list", "conversation.read", "web.search"} {
		name := name
		if err := reg.Register(tools.Tool{Name: name, Description: name, AccessLevel: domain.AccessRead, Parameters: map[string]any{"type": "object"}, Handler: func(context.Context, map[string]any) (any, error) { return "ok", nil }}); err != nil {
			t.Fatal(err)
		}
	}
	profile := config.Default().LLM.Chat
	profile.SupportsTools = true
	var gotTools []llm.ToolDefinition
	var gotSystem string
	mock := &mockLLM{
		profile: profile,
		handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
			gotTools = req.Tools
			gotSystem = systemPromptText(req.Messages)
			return llm.ChatResponse{Model: "mock", Content: "found"}, nil
		},
	}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, reg, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())

	noTools := false
	svc.SetDecisionContextHook(func(context.Context, DecisionContext) DecisionHints {
		return DecisionHints{
			Intent:       "discuss",
			RoutedTool:   "conversation.search",
			Text:         "- tool_required: false (confidence 0.79)",
			ToolRequired: &noTools,
		}
	})
	conv, err := svc.CreateConversation(context.Background(), "", "Recall test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	// Seed >2 messages so prior > 2 branch would skip overview without recall trigger.
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "user", Content: "m1"})
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "assistant", Content: "a1"})
	_, _ = svc.AppendMessage(context.Background(), StoredMessage{Conversation: conv.ID, Role: "user", Content: "m2"})

	if _, err := svc.RunTurn(context.Background(), conv.ID, "почему когда я отправлял тебе это в одной из переписок", nil); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	gotNames := map[string]bool{}
	for _, tool := range gotTools {
		gotNames[tool.Function.Name] = true
	}
	for _, want := range []string{"memory.search", "conversation.search", "conversation.list", "conversation.read"} {
		if !gotNames[want] {
			t.Fatalf("expected recall tool %q to be retained, got %+v", want, gotNames)
		}
	}
	if gotNames["web.search"] {
		t.Fatalf("did not expect non-recall tool web.search to be retained")
	}
	if strings.Contains(gotSystem, "tool_required: false") {
		t.Fatalf("expected tool_required: false to be stripped from recall prompt, got: %s", gotSystem)
	}
	if !strings.Contains(gotSystem, "conversation.read") {
		t.Fatalf("expected recall guidance in system prompt, got: %s", gotSystem)
	}
}

func TestRunTurnWrapUpOnSoftDeadlineReturnsSynthesizedAnswer(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "wrapup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), store)
	if err := reg.Register(tools.Tool{
		Name:        "project.slow_lookup",
		Description: "slow lookup",
		AccessLevel: domain.AccessRead,
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		Handler: func(context.Context, map[string]any) (any, error) {
			time.Sleep(1500 * time.Millisecond)
			return map[string]any{"fact": "Alexey, age 32, Go developer"}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	profile := config.Default().LLM.Chat
	profile.SupportsTools = true
	var wrapUpToolsCount = -1
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, step int) (llm.ChatResponse, error) {
		if step == 1 {
			return llm.ChatResponse{
				Model: "mock",
				ToolCalls: []llm.ToolCall{{
					ID:       "tc_slow",
					Type:     "function",
					Function: llm.FunctionCall{Name: "project.slow_lookup", Arguments: `{}`},
				}},
			}, nil
		}
		wrapUpToolsCount = len(req.Tools)
		return llm.ChatResponse{Model: "mock", Content: "Итог по найденным данным: Alexey, 32."}, nil
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	// loopTimeout = 2s -> softDeadline = ~1.33s, wrapUpReserve = ~0.66s.
	svc := NewService(store, mgr, reg, nil, security.NewRedactor(), 5, 2)
	defer svc.Shutdown(context.Background())

	conv, err := svc.CreateConversation(context.Background(), "", "Wrap up test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := svc.RunTurn(context.Background(), conv.ID, "Найди инфо обо мне", nil)
	if err != nil {
		t.Fatalf("expected wrap-up synthesis instead of error, got %v", err)
	}
	if wrapUpToolsCount != 0 {
		t.Fatalf("expected wrap-up call to have 0 tools, got %d", wrapUpToolsCount)
	}
	if !strings.Contains(msg.Content, "Alexey, 32") {
		t.Fatalf("expected synthesized answer, got %q", msg.Content)
	}
}

func TestRunTurnPreservesPartialStreamedAnswerOnDeadline(t *testing.T) {
	store, err := storage.Open(filepath.Join(t.TempDir(), "partial.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	profile := config.Default().LLM.Chat
	profile.SupportsStream = true
	mock := &mockLLM{profile: profile, handler: func(req llm.ChatRequest, _ int) (llm.ChatResponse, error) {
		return llm.ChatResponse{Model: "mock", Content: "Частичный ответ уже получен"}, context.DeadlineExceeded
	}}
	mgr := llm.NewManager(config.Default().LLM, security.NewRedactor())
	mgr.SetProviders(mock, nil, mock)
	svc := NewService(store, mgr, nil, nil, security.NewRedactor(), 5, 30)
	defer svc.Shutdown(context.Background())

	conv, err := svc.CreateConversation(context.Background(), "", "Partial test", "ru")
	if err != nil {
		t.Fatal(err)
	}
	initial, _, _, _, unsub := svc.SubscribeCursor(conv.ID, 0)
	_ = initial
	defer unsub()

	final, err := svc.RunTurn(context.Background(), conv.ID, "Расскажи", nil)
	if err != nil {
		t.Fatalf("expected partial preservation to succeed cleanly, got err=%v", err)
	}
	if !strings.Contains(final.Content, "Частичный ответ уже получен") || !strings.Contains(final.Content, "Генерация прервалась") {
		t.Fatalf("expected partial content + interruption notice, got %q", final.Content)
	}

	// Post-completion cursor replay within TTL should still expose the terminal partial done event.
	replay, active, _, _, unsub2 := svc.SubscribeCursor(conv.ID, 0)
	defer unsub2()
	if active {
		t.Fatal("expected active=false after turn finished")
	}
	var sawPartialDone bool
	for _, ev := range replay {
		if ev.Type == "done" && ev.Partial {
			sawPartialDone = true
		}
	}
	if !sawPartialDone {
		t.Fatalf("expected done(Partial=true) in post-completion cursor replay, got %+v", replay)
	}
}

func TestSubscribeCursorReplayFromSeqWithoutDrops(t *testing.T) {
	svc := NewService(nil, nil, nil, nil, security.NewRedactor(), 5, 30)
	convID := "conv_cursor"
	svc.mu.Lock()
	svc.activeRuns[convID] = func() {}
	svc.activeIDs[convID] = "run_1"
	svc.mu.Unlock()

	for i := 0; i < 400; i++ {
		svc.emitForRun(convID, "run_1", StreamEvent{Type: "delta", Content: "x"})
	}
	initial, active, _, drain, unsub := svc.SubscribeCursor(convID, 395)
	defer unsub()
	if !active || len(initial) != 5 {
		t.Fatalf("expected active=true and 5 events after seq=395, got active=%v len=%d", active, len(initial))
	}
	svc.emitForRun(convID, "run_1", StreamEvent{Type: "done", Content: "done"})
	tail, _ := drain(400)
	if len(tail) != 1 || tail[0].Type != "done" || tail[0].Seq != 401 {
		t.Fatalf("expected done at seq=401, got %+v", tail)
	}
}
