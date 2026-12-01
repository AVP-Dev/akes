package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/execruntime"
	"github.com/AVP-Dev/akes/internal/providers"
)

func TestAppExecutionRuntime_ConversationEndToEndAndArtifacts(t *testing.T) {
	a := newTestApp(t)
	a.Config.Execution.AllowedLocalEndpoints = []string{"127.0.0.1"}

	caps := a.ExecRuntime.ProbeCapabilities(context.Background())
	if !caps.ExecutionAvailable || !caps.SandboxVerified {
		t.Skipf("verified sandbox unavailable: backend=%s err=%s", caps.SandboxBackend, caps.SandboxError)
	}
	if !caps.Languages[execruntime.LangPython].Available {
		t.Skip("python3 unavailable on host")
	}

	var llmCalls atomic.Int32
	var wsIDCaptured string

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE := func(payload any) {
			b, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		}

		switch step {
		case 1:
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_ws_1",
							"type":  "function",
							"function": map[string]any{
								"name":      "workspace_create",
								"arguments": `{"type":"conversation"}`,
							},
						}},
					},
				}},
			})
		case 2:
			// Inspect tool output from request body to grab workspace_id.
			var reqBody struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			for i := len(reqBody.Messages) - 1; i >= 0; i-- {
				if reqBody.Messages[i].Role == "tool" {
					var wsOut struct {
						WorkspaceID string `json:"workspace_id"`
					}
					if json.Unmarshal([]byte(reqBody.Messages[i].Content), &wsOut) == nil && wsOut.WorkspaceID != "" {
						wsIDCaptured = wsOut.WorkspaceID
						break
					}
				}
			}
			// First run an intentionally broken Python script to test error recovery.
			argsJSON, _ := json.Marshal(map[string]any{
				"workspace_id": wsIDCaptured,
				"language":     "python",
				"code":         "print(1 / 0)",
			})
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_exec_fail",
							"type":  "function",
							"function": map[string]any{
								"name":      "code_execute",
								"arguments": string(argsJSON),
							},
						}},
					},
				}},
			})
		case 3:
			// Write corrected script and execute it to produce CSV + PNG artifacts.
			argsWrite, _ := json.Marshal(map[string]any{
				"workspace_id": wsIDCaptured,
				"path":         "calc.py",
				"content": `import base64
with open("report.csv", "w") as f:
    f.write("metric,value\nok,42\n")
# 1x1 transparent PNG
png_b64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
with open("chart.png", "wb") as f:
    f.write(base64.b64decode(png_b64))
print("calculated=42")
`,
			})
			argsExec, _ := json.Marshal(map[string]any{
				"workspace_id": wsIDCaptured,
				"language":     "python",
				"script_path":  "calc.py",
			})
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{
							{
								"index": 0,
								"id":    "call_write_fix",
								"type":  "function",
								"function": map[string]any{
									"name":      "file_write",
									"arguments": string(argsWrite),
								},
							},
							{
								"index": 1,
								"id":    "call_exec_ok",
								"type":  "function",
								"function": map[string]any{
									"name":      "code_execute",
									"arguments": string(argsExec),
								},
							},
						},
					},
				}},
			})
		case 4:
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"content": "Computation succeeded (42) and generated report.csv and chart.png.",
					},
				}},
			})
		case 5:
			// Second turn: reuse conversation workspace and read calc.py.
			argsWS, _ := json.Marshal(map[string]any{"type": "conversation"})
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_ws_2",
							"type":  "function",
							"function": map[string]any{
								"name":      "workspace_create",
								"arguments": string(argsWS),
							},
						}},
					},
				}},
			})
		case 6:
			argsRead, _ := json.Marshal(map[string]any{
				"workspace_id": wsIDCaptured,
				"path":         "calc.py",
			})
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    "call_read_2",
							"type":  "function",
							"function": map[string]any{
								"name":      "file_read",
								"arguments": string(argsRead),
							},
						}},
					},
				}},
			})
		default:
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"content": "Persisted workspace still has calc.py.",
					},
				}},
			})
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	alice := pipelineUser(t, a, "exec-alice")
	bob := pipelineUser(t, a, "exec-bob")

	conn, err := a.Providers.CreateConnection(alice, providers.CreateConnectionInput{
		Name:                "MockExec",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		Protocol:            "openai-compatible",
		BaseURL:             mockLLM.URL + "/v1",
		ModelID:             "mock-exec-model",
		AllowPrivateNetwork: true,
		Capabilities: &providers.Capabilities{
			Chat:      providers.CapSupported,
			Streaming: providers.CapSupported,
			Tools:     providers.CapSupported,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Providers.SetRoleProfile(alice, "user", "", "conversation", conn.ID, "mock-exec-model", ""); err != nil {
		t.Fatal(err)
	}

	conv, err := a.Conversation.CreateConversation(alice, "", "Exec Test", "en")
	if err != nil {
		t.Fatal(err)
	}

	_, events, unsub := a.Conversation.SubscribeWithReplay(conv.ID)
	defer unsub()

	msg1, err := a.Conversation.RunTurn(alice, conv.ID, "Compute 42 and generate report.csv + chart.png", nil)
	if err != nil {
		t.Fatalf("RunTurn 1 failed: %v", err)
	}
	if !strings.Contains(msg1.Content, "42") {
		t.Fatalf("unexpected msg1 content: %q", msg1.Content)
	}
	if got := llmCalls.Load(); got != 4 {
		t.Fatalf("expected exactly 4 primary LLM calls (no extra execution LLM calls), got %d", got)
	}

	var doneEvent conversation.StreamEvent
	deadline := time.After(2 * time.Second)
	for doneEvent.Type == "" {
		select {
		case ev := <-events:
			if ev.Type == "done" {
				doneEvent = ev
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE done event")
		}
	}
	if len(doneEvent.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts on done event, got %+v", doneEvent.Artifacts)
	}

	// Verify HTTP artifact download endpoint (CSP, nosniff, Content-Disposition, user isolation).
	var csvArt, pngArt execruntime.Artifact
	for _, art := range doneEvent.Artifacts {
		if art.Filename == "report.csv" {
			csvArt = art
		} else if art.Filename == "chart.png" {
			pngArt = art
		}
	}
	if csvArt.ID == "" || pngArt.ID == "" || !pngArt.IsImage || csvArt.IsImage {
		t.Fatalf("unexpected artifact metadata: csv=%+v png=%+v", csvArt, pngArt)
	}

	// Alice downloads CSV.
	reqCSV := httptest.NewRequest(http.MethodGet, csvArt.DownloadURL, nil).WithContext(alice)
	reqCSV.SetPathValue("id", csvArt.ID)
	rrCSV := httptest.NewRecorder()
	a.handleServeArtifact(rrCSV, reqCSV)
	if rrCSV.Code != http.StatusOK || !strings.Contains(rrCSV.Body.String(), "ok,42") {
		t.Fatalf("serve CSV artifact failed: code=%d body=%q", rrCSV.Code, rrCSV.Body.String())
	}
	if rrCSV.Header().Get("Content-Security-Policy") != "default-src 'none'" || rrCSV.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing strict security headers: %v", rrCSV.Header())
	}
	if !strings.Contains(rrCSV.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("expected attachment disposition for CSV, got %q", rrCSV.Header().Get("Content-Disposition"))
	}

	// Bob cannot access Alice's artifact.
	reqBob := httptest.NewRequest(http.MethodGet, csvArt.DownloadURL, nil).WithContext(bob)
	reqBob.SetPathValue("id", csvArt.ID)
	rrBob := httptest.NewRecorder()
	a.handleServeArtifact(rrBob, reqBob)
	if rrBob.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-user artifact fetch, got %d", rrBob.Code)
	}

	// Verify capabilities HTTP handler.
	reqCap := httptest.NewRequest(http.MethodGet, "/api/execution/capabilities", nil).WithContext(alice)
	rrCap := httptest.NewRecorder()
	a.handleExecutionCapabilities(rrCap, reqCap)
	if rrCap.Code != http.StatusOK || !strings.Contains(rrCap.Body.String(), `"execution_available":true`) {
		t.Fatalf("unexpected capabilities response: code=%d body=%s", rrCap.Code, rrCap.Body.String())
	}

	// Second turn reuses persisted conversation workspace.
	msg2, err := a.Conversation.RunTurn(alice, conv.ID, "Inspect calc.py", nil)
	if err != nil {
		t.Fatalf("RunTurn 2 failed: %v", err)
	}
	if !strings.Contains(msg2.Content, "calc.py") {
		t.Fatalf("unexpected msg2 content: %q", msg2.Content)
	}

	// Load chat page data and verify MessageArtifacts contains msg1's artifacts.
	pageReq := httptest.NewRequest(http.MethodGet, "/?conv="+conv.ID, nil).WithContext(alice)
	pageData := a.loadPageData(alice, "chat", pageReq).(map[string]any)
	msgArts := pageData["MessageArtifacts"].(map[string][]execruntime.Artifact)
	if len(msgArts[msg1.ID]) != 2 {
		t.Fatalf("expected 2 persisted artifacts bound to msg1 %s, got %+v", msg1.ID, msgArts)
	}

	// Deleting conversation cleans up artifacts & conversation workspace.
	if err := a.Conversation.DeleteConversation(alice, conv.ID); err != nil {
		t.Fatal(err)
	}
	rrAfterDel := httptest.NewRecorder()
	a.handleServeArtifact(rrAfterDel, reqCSV)
	if rrAfterDel.Code != http.StatusNotFound {
		t.Fatalf("expected artifact 404 after conversation deletion, got %d", rrAfterDel.Code)
	}
}

func TestAppExecutionRuntime_FailedStatusUIAndEditRerunLoop(t *testing.T) {
	a := newTestApp(t)
	a.Config.Execution.AllowedLocalEndpoints = []string{"127.0.0.1"}

	caps := a.ExecRuntime.ProbeCapabilities(context.Background())
	if !caps.ExecutionAvailable || !caps.SandboxVerified || !caps.Languages[execruntime.LangPython].Available {
		t.Skipf("verified sandbox or python3 unavailable: backend=%s err=%s", caps.SandboxBackend, caps.SandboxError)
	}

	var llmCalls atomic.Int32
	var wsIDCaptured string

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE := func(payload map[string]any) {
			b, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		}
		var reqBody struct {
			Messages []struct {
				Role    string `json:"role"`
				Name    string `json:"name"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		for _, m := range reqBody.Messages {
			if m.Role == "tool" && m.Name == "workspace_create" && strings.Contains(m.Content, `"workspace_id"`) {
				var parsed struct {
					WorkspaceID string `json:"workspace_id"`
				}
				if json.Unmarshal([]byte(m.Content), &parsed) == nil && parsed.WorkspaceID != "" {
					wsIDCaptured = parsed.WorkspaceID
				}
			}
		}

		emitToolCall := func(id, name string, args map[string]any) {
			argsJSON, _ := json.Marshal(args)
			writeSSE(map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    id,
							"type":  "function",
							"function": map[string]any{
								"name":      name,
								"arguments": string(argsJSON),
							},
						}},
					},
				}},
			})
		}

		switch {
		case step == 1:
			emitToolCall("c1", "workspace_create", map[string]any{"type": "temporary"})
		case step == 2:
			emitToolCall("c2", "file_write", map[string]any{"workspace_id": wsIDCaptured, "path": "solve.py", "content": "raise RuntimeError('err1')"})
		case step == 3:
			emitToolCall("c3", "code_execute", map[string]any{"workspace_id": wsIDCaptured, "language": "python", "script_path": "solve.py"})
		case step == 4:
			emitToolCall("c4", "file_write", map[string]any{"workspace_id": wsIDCaptured, "path": "solve.py", "content": "raise RuntimeError('err2')"})
		case step == 5:
			// Second execute with identical args after file_write.
			emitToolCall("c5", "code_execute", map[string]any{"workspace_id": wsIDCaptured, "language": "python", "script_path": "solve.py"})
		case step == 6:
			emitToolCall("c6", "file_write", map[string]any{"workspace_id": wsIDCaptured, "path": "solve.py", "content": "print('SOLVED_V3')"})
		case step == 7:
			// Third execute with identical script_path args must NOT be blocked by loop guard after file_write.
			emitToolCall("c7", "code_execute", map[string]any{"workspace_id": wsIDCaptured, "language": "python", "script_path": "solve.py"})
		case step == 8:
			writeSSE(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "Fixed on attempt 3: SOLVED_V3."}}}})
		default:
			// Turn 2 tests genuine unedited loop guard: identical code_execute without file_write stops on attempt 3.
			emitToolCall("loop_"+string(rune('0'+step)), "code_execute", map[string]any{"workspace_id": wsIDCaptured, "language": "python", "script_path": "solve.py"})
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	alice := pipelineUser(t, a, "exec-loop-alice")
	conn, err := a.Providers.CreateConnection(alice, providers.CreateConnectionInput{
		Name:                "MockExecLoop",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		Protocol:            "openai-compatible",
		BaseURL:             mockLLM.URL + "/v1",
		ModelID:             "mock-loop-model",
		AllowPrivateNetwork: true,
		Capabilities:        &providers.Capabilities{Chat: providers.CapSupported, Streaming: providers.CapSupported, Tools: providers.CapSupported},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Providers.SetRoleProfile(alice, "user", "", "conversation", conn.ID, "mock-loop-model", ""); err != nil {
		t.Fatal(err)
	}
	conv, err := a.Conversation.CreateConversation(alice, "", "Loop + Failure Status", "en")
	if err != nil {
		t.Fatal(err)
	}

	_, events, unsub := a.Conversation.SubscribeWithReplay(conv.ID)
	defer unsub()

	msg1, err := a.Conversation.RunTurn(alice, conv.ID, "Iterate and fix solve.py", nil)
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if !strings.Contains(msg1.Content, "SOLVED_V3") {
		t.Fatalf("expected successful completion after 3 edit+rerun attempts, got %q", msg1.Content)
	}

	var execEvents []conversation.StreamEvent
	deadline := time.After(2 * time.Second)
	for doneSeen := false; !doneSeen; {
		select {
		case ev := <-events:
			if ev.Type == "tool_result" && ev.Tool == "code_execute" {
				execEvents = append(execEvents, ev)
			}
			if ev.Type == "done" {
				doneSeen = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for done event")
		}
	}
	if len(execEvents) != 3 {
		t.Fatalf("expected 3 code_execute tool_result SSE events, got %d (%+v)", len(execEvents), execEvents)
	}
	if execEvents[0].OK || execEvents[0].Status != "failed" || execEvents[0].ExitCode == nil || *execEvents[0].ExitCode == 0 {
		t.Fatalf("expected failed SSE metadata for attempt 1, got %+v", execEvents[0])
	}
	if execEvents[1].OK || execEvents[1].Status != "failed" || execEvents[1].ExitCode == nil || *execEvents[1].ExitCode == 0 {
		t.Fatalf("expected failed SSE metadata for attempt 2, got %+v", execEvents[1])
	}
	if !execEvents[2].OK || execEvents[2].Status != "completed" || execEvents[2].ExitCode == nil || *execEvents[2].ExitCode != 0 {
		t.Fatalf("expected completed SSE metadata for attempt 3, got %+v", execEvents[2])
	}

	// Genuine unedited repeat loop must still be stopped cleanly.
	msg2, err := a.Conversation.RunTurn(alice, conv.ID, "Repeat identical call without edits", nil)
	if err != nil {
		t.Fatalf("RunTurn 2 failed: %v", err)
	}
	if !strings.Contains(strings.ToLower(msg2.Content), "loop guard") {
		t.Fatalf("expected unedited identical calls to trigger loop guard, got %q", msg2.Content)
	}
}
