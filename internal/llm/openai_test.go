package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestOpenAIPayloadUsesConfiguredSamplingAndOnlySupportedFields(t *testing.T) {
	profile := config.Default().LLM.Chat
	profile.ModelID = "nvidia/nemotron-test"
	profile.APIKey = "unit-test-key"
	profile.MaxOutputTokens = 777
	profile.Temperature = 0.15
	profile.UseTemperature = true
	profile.SupportsTools = true
	client := NewOpenAIClient(profile, security.NewRedactor())
	payloadBytes, err := client.buildPayload(ChatRequest{
		Messages: []Message{{Role: "system", Content: "system"}, {Role: "user", Content: "hello"}},
		Tools:    []ToolDefinition{{Type: "function", Function: FunctionSchema{Name: "project.list", Description: "List projects", Parameters: map[string]any{"type": "object"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err = json.Unmarshal(payloadBytes, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["model"] != profile.ModelID || payload["max_tokens"] != float64(777) || payload["temperature"] != 0.15 || payload["tool_choice"] != "auto" {
		t.Fatalf("unexpected configured request fields: %s", payloadBytes)
	}
	if _, ok := payload["top_p"]; ok {
		t.Fatal("adapter should not send an unconfigured top_p")
	}
	if _, ok := payload["stop"]; ok {
		t.Fatal("adapter should not send unconfigured stop sequences")
	}
	if _, ok := payload["reasoning"]; ok {
		t.Fatal("adapter should not send an unconfigured reasoning setting")
	}
	msgs, ok := payload["messages"].([]any)
	if !ok || len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["role"] != "user" {
		t.Fatalf("unexpected message roles/order: %#v", payload["messages"])
	}
}

func TestOpenAIUsageNormalizesReportedCachedAndReasoningTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"provider/model-v2","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":60},"completion_tokens_details":{"reasoning_tokens":8}}}`))
	}))
	defer srv.Close()
	profile := config.Default().LLM.Chat
	profile.BaseURL = srv.URL + "/v1"
	profile.APIKey = "mock-key"
	profile.AllowPrivateNetwork = true
	client := NewOpenAIClient(profile, security.NewRedactor())
	resp, err := client.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if resp.Usage.PromptTokens != 100 || resp.Usage.CompletionTokens != 20 || resp.Usage.TotalTokens != 120 || resp.Usage.CachedTokens != 60 || resp.Usage.ReasoningTokens != 8 {
		t.Fatalf("provider usage was not normalized: %+v", resp.Usage)
	}
}

func TestOpenAIPayloadOmitsTemperatureWhenNotEnabled(t *testing.T) {
	profile := config.Default().LLM.Chat
	profile.APIKey = "unit-test-key"
	profile.UseTemperature = false
	client := NewOpenAIClient(profile, security.NewRedactor())
	payload, err := client.buildPayload(ChatRequest{Messages: []Message{{Role: "user", Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, exists := decoded["temperature"]; exists {
		t.Fatalf("temperature was sent without an explicit model-specific setting: %s", payload)
	}
}

func TestOpenAIBuildPayloadSanitizesNullSchemaConstraints(t *testing.T) {
	prof := config.Default().LLM.Chat
	prof.BaseURL = "http://example.com/v1"
	prof.APIKey = "mock-key"
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))
	payloadBytes, err := client.buildPayload(ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{{
			Type: "function",
			Function: FunctionSchema{
				Name: "mcp.server.tool",
				Parameters: map[string]any{
					"type":     "object",
					"required": nil,
					"properties": map[string]any{
						"value": map[string]any{"type": "array", "items": nil},
					},
				},
			},
		}},
	})
	if err != nil {
		t.Fatalf("repairable null constraints must be sanitized, not rejected: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		t.Fatal(err)
	}
	tools, ok := payload["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("expected one sanitized tool in payload: %s", payloadBytes)
	}
	params, ok := tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("sanitized tool parameters missing: %s", payloadBytes)
	}
	if _, exists := params["required"]; exists {
		t.Fatalf("null required must not reach the provider: %s", payloadBytes)
	}
	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatalf("sanitized properties missing: %s", payloadBytes)
	}
	valueSchema, ok := props["value"].(map[string]any)
	if !ok {
		t.Fatalf("sanitized value schema missing: %s", payloadBytes)
	}
	if _, exists := valueSchema["items"]; exists {
		t.Fatalf("null items must be dropped, not sent to the provider: %s", payloadBytes)
	}
}

func TestOpenAIBuildPayloadRejectsUnrepairableSchema(t *testing.T) {
	prof := config.Default().LLM.Chat
	prof.BaseURL = "http://example.com/v1"
	prof.APIKey = "mock-key"
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))
	_, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{{
			Type: "function",
			Function: FunctionSchema{
				Name: "bad",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"x": map[string]any{"type": 123},
					},
				},
			},
		}},
	})
	if err == nil {
		t.Fatal("expected schema validation error")
	}
}

func TestOpenAIStreamAndToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"model":"meta/llama-3.3-70b-instruct","choices":[{"delta":{"content":"Inspecting "},"finish_reason":""}]}`,
			`{"model":"meta/llama-3.3-70b-instruct","choices":[{"delta":{"content":"repo."},"finish_reason":""}]}`,
			`{"model":"meta/llama-3.3-70b-instruct","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"fs.read","arguments":"{\"path\":"}}]},"finish_reason":""}]}`,
			`{"model":"meta/llama-3.3-70b-instruct","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"main.go\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.ModelID = "meta/llama-3.3-70b-instruct"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	var streamed string
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "check main.go"}},
	}, func(d StreamDelta) {
		streamed += d.Content
	})
	if err != nil {
		t.Fatalf("stream failed: %v", err)
	}
	if streamed != "Inspecting repo." || res.Content != "Inspecting repo." {
		t.Fatalf("unexpected streamed content: %q / %q", streamed, res.Content)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "fs.read" || res.ToolCalls[0].Function.Arguments != `{"path":"main.go"}` {
		t.Fatalf("unexpected tool calls: %+v", res.ToolCalls)
	}
	if res.Usage.TotalTokens != 15 {
		t.Fatalf("expected 15 total tokens, got %d", res.Usage.TotalTokens)
	}
}

func TestOpenAIStreamCanOutliveConfiguredWholeRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ": stream opened\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(1100 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: {\"model\":\"test-model\",\"choices\":[{\"delta\":{\"content\":\"completed\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	profile := config.Default().LLM.Chat
	profile.BaseURL = srv.URL
	profile.APIKey = "mock-key"
	profile.TimeoutSeconds = 1
	profile.SupportsStream = true
	profile.AllowPrivateNetwork = true
	client := NewOpenAIClient(profile, security.NewRedactor("mock-key"))
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "take your time"}},
	}, nil)
	if err != nil {
		t.Fatalf("stream exceeding the whole-request timeout should complete: %v", err)
	}
	if res.Content != "completed" {
		t.Fatalf("expected completed streamed content, got %q", res.Content)
	}
}

func TestOpenAIRateLimitRetryAndVisionGuard(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "test-model",
			"choices": []map[string]any{{
				"message":       map[string]any{"content": "ok after retry"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL
	prof.APIKey = "mock-key"
	prof.SupportsVision = false
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	res, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil || res.Content != "ok after retry" || attempts.Load() != 2 {
		t.Fatalf("expected retry success, got res=%+v err=%v attempts=%d", res, err, attempts.Load())
	}

	// Non-vision model must refuse image payload rather than pretending
	_, err = client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{
			Role: "user",
			Parts: []ContentPart{
				{Type: "text", Text: "describe"},
				{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,AAAA"}},
			},
		}},
	})
	if !errors.Is(err, ErrVisionUnsupported) {
		t.Fatalf("expected ErrVisionUnsupported, got %v", err)
	}
}

func TestOpenAIStreamReasoningAndInlineThinkTags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"model":"deepseek-r1","choices":[{"delta":{"reasoning_content":"step 1 "},"finish_reason":""}]}`,
			`{"model":"deepseek-r1","choices":[{"delta":{"content":"<thi"},"finish_reason":""}]}`,
			`{"model":"deepseek-r1","choices":[{"delta":{"content":"nk>step 2</thi"},"finish_reason":""}]}`,
			`{"model":"deepseek-r1","choices":[{"delta":{"content":"nk>\nПривет!"},"finish_reason":"stop"}]}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.ModelID = "deepseek-r1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	var gotReasoning, gotContent string
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(d StreamDelta) {
		gotReasoning += d.Reasoning
		gotContent += d.Content
	})
	if err != nil {
		t.Fatalf("stream failed: %v", err)
	}
	if gotReasoning != "step 1 step 2" || res.Reasoning != "step 1 step 2" {
		t.Fatalf("unexpected reasoning: streamed=%q res=%q", gotReasoning, res.Reasoning)
	}
	if res.Content != "Привет!" || gotContent != "\nПривет!" {
		t.Fatalf("unexpected content: streamed=%q res=%q", gotContent, res.Content)
	}
}

func TestOpenAIChatStripsKnownSpecialTokenInReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Answer","reasoning_content":"think <|end_message|> done"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	res, err := client.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat error: %v", err)
	}
	if strings.Contains(res.Reasoning, "end_message") {
		t.Fatalf("special token leaked in reasoning: %q", res.Reasoning)
	}
}

func TestOpenAIStreamStripsKnownSpecialToken(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"content":"Hello <|message_model|> world"},"finish_reason":"stop"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ch := range chunks {
			_, _ = w.Write([]byte("data: " + ch + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(d StreamDelta) { streamed.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if strings.Contains(streamed.String(), "message_model") || strings.Contains(res.Content, "message_model") {
		t.Fatalf("known special token leaked: streamed=%q final=%q", streamed.String(), res.Content)
	}
}

func TestOpenAIStreamRejectsUnknownSpecialToken(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"content":"Hello <|unknown_proto|> world"},"finish_reason":"stop"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ch := range chunks {
			_, _ = w.Write([]byte("data: " + ch + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	_, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(StreamDelta) {})
	if err == nil {
		t.Fatal("expected error for unknown protocol marker")
	}
}

func TestOpenAIStreamSpecialTokenSplitAcrossChunks(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"content":"Hello <"},"finish_reason":""}]}`,
		`{"choices":[{"delta":{"content":"|message_model|> world"},"finish_reason":"stop"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ch := range chunks {
			_, _ = w.Write([]byte("data: " + ch + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(d StreamDelta) { streamed.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if strings.Contains(streamed.String(), "message_model") || strings.Contains(res.Content, "message_model") {
		t.Fatalf("split special token leaked: streamed=%q final=%q", streamed.String(), res.Content)
	}
}

func TestOpenAIStreamSpecialTokenOneCharPerChunk(t *testing.T) {
	token := "<|message_model|>"
	chunks := make([]string, 0, len(token))
	for _, r := range token {
		chunks = append(chunks, string(r))
	}
	// wrap in a content delta per character
	deltas := make([]string, len(chunks))
	for i, c := range chunks {
		deltas[i] = `{"choices":[{"delta":{"content":"` + c + `"},"finish_reason":""}]}`
	}
	deltas[len(deltas)-1] = `{"choices":[{"delta":{"content":"` + chunks[len(chunks)-1] + `"},"finish_reason":"stop"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range deltas {
			_, _ = w.Write([]byte("data: " + d + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, func(d StreamDelta) { streamed.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if strings.Contains(streamed.String(), "message_model") || strings.Contains(res.Content, "message_model") {
		t.Fatalf("token leaked: streamed=%q final=%q", streamed.String(), res.Content)
	}
}

func TestOpenAIStreamMultipleKnownMarkersOneChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"a<|message_model|>b<|end_message|>c\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, func(d StreamDelta) { streamed.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if strings.Contains(streamed.String(), "<|") || strings.Contains(res.Content, "<|") {
		t.Fatalf("markers leaked: streamed=%q final=%q", streamed.String(), res.Content)
	}
}

func TestOpenAIStreamUnclosedMarkerAtEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello <|message_model\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	_, err := client.Stream(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, func(StreamDelta) {})
	if err == nil {
		t.Fatal("expected error for unclosed marker at EOF")
	}
}

func TestOpenAIChatUnknownMarkerInReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Answer","reasoning_content":"think <|unknown_proto|> done"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	_, err := client.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err == nil {
		t.Fatal("expected error for unknown marker in reasoning")
	}
}

func TestOpenAISanitizesDottedToolNamesOnWire(t *testing.T) {
	var seenToolName string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
			fn := tools[0].(map[string]any)["function"].(map[string]any)
			seenToolName = fn["name"].(string)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "test-model",
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "",
					"tool_calls": []map[string]any{{
						"id":       "call_1",
						"type":     "function",
						"function": map[string]any{"name": "memory_search", "arguments": `{"query":"test"}`},
					}},
				},
				"finish_reason": "tool_calls",
			}},
		})
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	res, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{{
			Type:     "function",
			Function: FunctionSchema{Name: "memory.search", Description: "search"},
		}},
	})
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	if seenToolName != "memory_search" {
		t.Fatalf("expected sanitized wire tool name memory_search, got %q", seenToolName)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "memory.search" {
		t.Fatalf("expected restored tool call name memory.search, got %+v", res.ToolCalls)
	}
}

func TestRecoverTextToolCalls(t *testing.T) {
	tools := []ToolDefinition{{
		Type:     "function",
		Function: FunctionSchema{Name: "web.search", Description: "search"},
	}}
	wireToOrig := buildWireToolMap(tools)

	calls, cleaned := recoverTextToolCalls(`web_search{query:<|"|>маранда<|"|>}`, tools, wireToOrig)
	if len(calls) != 1 || calls[0].Function.Name != "web.search" {
		t.Fatalf("expected recovered web.search call, got %+v", calls)
	}
	if calls[0].Function.Arguments != `{"query":"маранда"}` {
		t.Fatalf("unexpected args: %s", calls[0].Function.Arguments)
	}
	if cleaned != "" {
		t.Fatalf("expected cleaned content to be empty, got %q", cleaned)
	}
}

func TestOpenAIClientSurfacesHTTP400BodyRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad tool_call_id for key mock-key"}`))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor("mock-key"))

	_, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected HTTP 400 error")
	}
	if !strings.Contains(err.Error(), "LLM HTTP 400") || !strings.Contains(err.Error(), "bad tool_call_id") {
		t.Fatalf("expected HTTP 400 detail in error, got: %v", err)
	}
	if strings.Contains(err.Error(), "mock-key") {
		t.Fatalf("expected API key to be redacted from error, got: %v", err)
	}
}

func TestBuildWireToolMapsAvoidsDottedAndUnderscoreCollision(t *testing.T) {
	tools := []ToolDefinition{
		{Type: "function", Function: FunctionSchema{Name: "file.write"}},
		{Type: "function", Function: FunctionSchema{Name: "file_write"}},
		{Type: "function", Function: FunctionSchema{Name: "memory.search"}},
	}
	origToWire, wireToOrig := buildWireToolMaps(tools)
	if origToWire["file_write"] != "file_write" {
		t.Fatalf("exact underscore tool must keep its wire name, got %q", origToWire["file_write"])
	}
	if origToWire["file.write"] == "file_write" || origToWire["file.write"] == "" {
		t.Fatalf("dotted tool must be disambiguated when colliding with exact underscore tool, got %q", origToWire["file.write"])
	}
	if origToWire["memory.search"] != "memory_search" {
		t.Fatalf("non-colliding dotted tool must keep underscore mapping, got %q", origToWire["memory.search"])
	}
	calls := []ToolCall{
		{ID: "1", Function: FunctionCall{Name: origToWire["file_write"]}},
		{ID: "2", Function: FunctionCall{Name: origToWire["file.write"]}},
		{ID: "3", Function: FunctionCall{Name: origToWire["memory.search"]}},
	}
	restoreToolCallNames(calls, wireToOrig)
	if calls[0].Function.Name != "file_write" || calls[1].Function.Name != "file.write" || calls[2].Function.Name != "memory.search" {
		t.Fatalf("unexpected restored tool names: %+v", calls)
	}
}

func TestRecoverDSMLToolCalls(t *testing.T) {
	tools := []ToolDefinition{{
		Type:     "function",
		Function: FunctionSchema{Name: "web.search", Description: "search"},
	}}
	wireToOrig := buildWireToolMap(tools)

	raw := `Checking online.<｜DSML｜ calls><｜DSML｜ invoke name="web_search"><｜DSML｜ parameter name="query" string="true">GPT-6 Astra OpenAI release</｜DSML｜ parameter><｜DSML｜ parameter name="limit" string="false">5</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>`
	calls, cleaned := recoverTextToolCalls(raw, tools, wireToOrig)
	if len(calls) != 1 || calls[0].Function.Name != "web.search" {
		t.Fatalf("expected recovered web.search call, got %+v", calls)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid recovered json args %q: %v", calls[0].Function.Arguments, err)
	}
	if args["query"] != "GPT-6 Astra OpenAI release" {
		t.Fatalf("unexpected query arg: %#v", args["query"])
	}
	if args["limit"] != float64(5) {
		t.Fatalf("unexpected numeric limit arg: %#v", args["limit"])
	}
	if cleaned != "Checking online." {
		t.Fatalf("expected cleaned content %q, got %q", "Checking online.", cleaned)
	}
}

func TestOpenAIStreamSuppressesDSMLAndRecoversToolCall(t *testing.T) {
	chunks := []string{
		`{"model":"deepseek/deepseek-v4.1-flash","choices":[{"delta":{"content":"Let me check. <｜DS"},"finish_reason":""}]}`,
		`{"model":"deepseek/deepseek-v4.1-flash","choices":[{"delta":{"content":"ML｜ calls><｜DSML｜ invoke name=\"web_search\">"},"finish_reason":""}]}`,
		`{"model":"deepseek/deepseek-v4.1-flash","choices":[{"delta":{"content":"<｜DSML｜ parameter name=\"query\" string=\"true\">GPT-6 Astra</｜DSML｜ parameter>"},"finish_reason":""}]}`,
		`{"model":"deepseek/deepseek-v4.1-flash","choices":[{"delta":{"content":"</｜DSML｜ invoke></｜DSML｜ calls>"},"finish_reason":"stop"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ch := range chunks {
			_, _ = w.Write([]byte("data: " + ch + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "check"}},
		Tools: []ToolDefinition{{
			Type:     "function",
			Function: FunctionSchema{Name: "web.search", Description: "search"},
		}},
	}, func(d StreamDelta) {
		streamed.WriteString(d.Content)
	})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	if strings.Contains(streamed.String(), "DSML") {
		t.Fatalf("streamed deltas leaked DSML markup: %q", streamed.String())
	}
	if streamed.String() != "Let me check. " {
		t.Fatalf("unexpected visible streamed text: %q", streamed.String())
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "web.search" {
		t.Fatalf("expected recovered web.search call, got %+v", res.ToolCalls)
	}
	if res.Content != "Let me check." {
		t.Fatalf("unexpected cleaned Content: %q", res.Content)
	}
}

func TestOpenAIStreamWithholdsGenericToolMarkup(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"content":"Verified. <tool_"},"finish_reason":""}]}`,
		`{"choices":[{"delta":{"content":"call><function=web_search><parameter name=\"query\">latest model pricing</parameter></function></tool_call> Answer follows. <tool_caller>literal tag</tool_caller>","tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"latest model pricing\"}"}}]},"finish_reason":"stop"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ch := range chunks {
			_, _ = w.Write([]byte("data: " + ch + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	var streamed strings.Builder
	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "verify"}},
		Tools:    []ToolDefinition{{Type: "function", Function: FunctionSchema{Name: "web.search", Description: "search"}}},
	}, func(d StreamDelta) { streamed.WriteString(d.Content) })
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	want := "Verified.  Answer follows. <tool_caller>literal tag</tool_caller>"
	if streamed.String() != want || res.Content != want {
		t.Fatalf("tool markup must be withheld without hiding similar literal tags: streamed=%q final=%q", streamed.String(), res.Content)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "web.search" {
		t.Fatalf("structured tool call should be retained: %+v", res.ToolCalls)
	}
}

func TestOpenAIChatStripsLeakedDSMLWhenToolsDisabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"deepseek/deepseek-v4.1-flash","choices":[{"message":{"role":"assistant","content":"<｜DSML｜ calls><｜DSML｜ invoke name=\"web_search\"><｜DSML｜ parameter name=\"query\" string=\"true\">test</｜DSML｜ parameter></｜DSML｜ invoke></｜DSML｜ calls>"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.SupportsTools = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	res, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat error: %v", err)
	}
	if len(res.ToolCalls) != 0 {
		t.Fatalf("expected no tool calls when req.Tools is empty, got %+v", res.ToolCalls)
	}
	if res.Content != "" {
		t.Fatalf("expected leaked DSML to be stripped from Content, got %q", res.Content)
	}
}

func TestOpenAIStreamMidStreamAndNonSSEErrorsDetected(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"upstream overloaded\",\"code\":503}}\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil || res.Content != "recovered" || attempts.Load() != 2 {
		t.Fatalf("expected retry on pre-token SSE error and success on attempt 2, got res=%+v err=%v attempts=%d", res, err, attempts.Load())
	}

	// Non-SSE JSON error returned with HTTP 200 must surface as error rather than empty success.
	srvJSONErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"invalid model quota","type":"quota_error"}}`))
	}))
	defer srvJSONErr.Close()
	prof.BaseURL = srvJSONErr.URL + "/v1"
	clientErr := NewOpenAIClient(prof, security.NewRedactor())
	if _, err := clientErr.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil); err == nil || !strings.Contains(err.Error(), "invalid model quota") {
		t.Fatalf("expected non-SSE JSON error to surface, got %v", err)
	}
}

func TestOpenAIStreamPartialContentPreservedOnContextDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>plan</think>Hello \"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	res, err := client.Stream(ctx, ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if res.Content != "Hello world" || res.Reasoning != "plan" {
		t.Fatalf("expected preserved partial content and reasoning, got content=%q reasoning=%q", res.Content, res.Reasoning)
	}
}

func TestOpenAIStreamRetriesPreDeltaEOFAndRespectsTTFTTimeout(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			// Close connection cleanly before sending any SSE data (EOF).
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, ": processing\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(110 * time.Millisecond) // > chunkIdleTimeout (60ms), < firstChunkTimeout (300ms)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	prof := config.Default().LLM.Chat
	prof.BaseURL = srv.URL + "/v1"
	prof.APIKey = "mock-key"
	prof.SupportsStream = true
	prof.AllowPrivateNetwork = true
	client := NewOpenAIClient(prof, security.NewRedactor())
	client.firstChunkTimeout = 300 * time.Millisecond
	client.chunkIdleTimeout = 60 * time.Millisecond

	res, err := client.Stream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("expected stream to recover after pre-delta EOF and slow TTFT, got %v", err)
	}
	if res.Content != "ok" || attempts.Load() != 2 {
		t.Fatalf("unexpected result=%+v attempts=%d", res, attempts.Load())
	}
}

func TestContentStreamFilterPlainLessThanAtChunkBoundary(t *testing.T) {
	// Ordinary '<' (HTML/code/comparison) split across chunks must be released
	// as soon as the next char is not '|', and a trailing '<' flushed at EOF.
	f := &ContentStreamFilter{}
	var out strings.Builder
	for _, chunk := range []string{"a <", "b and <div", "> x <", "|notclosed"} {
		out.WriteString(f.Feed(chunk))
	}
	if f.Invalid() {
		t.Fatal("plain '<' text must not be invalid before EOF flush")
	}
	// "<|notclosed" is held as a potential marker; Flush must flag it.
	out.WriteString(f.Flush())
	if !f.Invalid() {
		t.Fatal("unclosed <|... at EOF must be invalid after Flush")
	}
	if got := out.String(); got != "a <b and <div> x notclosed" && !strings.HasPrefix(got, "a <b and <div> x ") {
		t.Fatalf("plain '<' must pass through intact, got %q", got)
	}

	// Trailing lone '<' at EOF: held by Feed, released verbatim by Flush.
	g := &ContentStreamFilter{}
	head := g.Feed("value <")
	tail := g.Flush()
	if g.Invalid() {
		t.Fatal("lone trailing '<' at EOF must not be invalid")
	}
	if head+tail != "value <" {
		t.Fatalf("lone trailing '<' must survive Feed+Flush, got %q+%q", head, tail)
	}

	// Known marker split across chunks is stripped, surrounding text kept.
	h := &ContentStreamFilter{}
	joined := h.Feed("hi <") + h.Feed("|message_model|> there") + h.Flush()
	if h.Invalid() {
		t.Fatal("known split marker must not be invalid")
	}
	if joined != "hi  there" {
		t.Fatalf("known split marker must be stripped, got %q", joined)
	}
}

func TestRecoverJSONActionToolCalls(t *testing.T) {
	tools := []ToolDefinition{
		{Function: FunctionSchema{Name: "schedule.list"}},
		{Function: FunctionSchema{Name: "web.search"}},
	}
	_, wireToOrig := buildWireToolMaps(tools)

	// Weak-model leak observed in production: prose + {"action":"schedule_list"}.
	content := "Сверяю текущую задачу на 08:00 перед заменой промпта.{\"action\": \"schedule_list\"}"
	calls, cleaned := recoverTextToolCalls(content, tools, wireToOrig)
	if len(calls) != 1 {
		t.Fatalf("expected 1 recovered call, got %d cleaned=%q", len(calls), cleaned)
	}
	if calls[0].Function.Name != "schedule.list" {
		t.Fatalf("expected schedule.list, got %q", calls[0].Function.Name)
	}
	if strings.Contains(cleaned, "schedule_list") {
		t.Fatalf("recovered JSON must be removed from cleaned content, got %q", cleaned)
	}

	// Dotted name with args object.
	content2 := `{"tool":"web.search","args":{"query":"AI news"}}`
	calls2, _ := recoverTextToolCalls(content2, tools, wireToOrig)
	if len(calls2) != 1 || calls2[0].Function.Name != "web.search" || !strings.Contains(calls2[0].Function.Arguments, "AI news") {
		t.Fatalf("expected web.search with args, got %+v", calls2)
	}

	// Unknown action must not be converted (normal JSON stays content).
	content3 := `{"action":"unknown_tool","x":1} обычный текст`
	calls3, cleaned3 := recoverTextToolCalls(content3, tools, wireToOrig)
	if len(calls3) != 0 || cleaned3 != content3 {
		t.Fatalf("unknown action must stay untouched, calls=%+v cleaned=%q", calls3, cleaned3)
	}
}
