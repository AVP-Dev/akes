package conversation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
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
		secondPrompt = req.Messages[0].Content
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
	prompt := systemPromptForLang("en")
	for _, phrase := range []string{"Short follow-ups", "Current instructions override retrieved memory", "Keep ordinary discussion", "Use the task workflow when the user directly requests an implementation", "Do not mention internal approval workflows"} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("system prompt is missing behavior rule %q", phrase)
		}
	}
	if strings.Contains(prompt, "requires explicit user approval via task.create_draft") {
		t.Fatal("system prompt still directs ordinary code discussion into task approval")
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
}

func (m *mockMemHook) LoadUserPreferences(_ context.Context) ([]contextbuilder.MemorySnippet, error) {
	return []contextbuilder.MemorySnippet{{Title: "Pref", Content: "Dark mode"}}, nil
}

func (m *mockMemHook) RetrieveRelevant(_ context.Context, _, _ string, _ int) ([]contextbuilder.MemorySnippet, error) {
	m.retrieved.Store(true)
	return []contextbuilder.MemorySnippet{{Title: "Fact", Content: "AKES is Go"}}, nil
}

func (m *mockMemHook) ProposeFromTurn(_ context.Context, _, _, _, _ string) {}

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

	conv, err := svc.CreateConversation(context.Background(), "", "Order test", "en")
	if err != nil {
		t.Fatal(err)
	}

	_, ch, unsub := svc.SubscribeWithReplay(conv.ID)
	defer unsub()

	if _, err := svc.RunTurn(context.Background(), conv.ID, "Stop old-web", nil); err != nil {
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
