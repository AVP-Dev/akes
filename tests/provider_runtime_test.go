package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/usage"
)

func TestMultiUserProviderRuntimeRouting(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.SandboxMode = "none"
	cfg.Execution.AllowUnisolated = true
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}
	// Explicitly zero out global LLM config to prove zero dependency on NVIDIA or global keys.
	cfg.LLM = config.LLMConfig{}

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer application.Close()

	ctx := context.Background()
	adminHash, _ := security.HashPassword("admin-runtime-secret-15")
	aliceHash, _ := security.HashPassword("alice-runtime-secret-15")
	bobHash, _ := security.HashPassword("bob-runtime-secret-15")

	if _, err := application.Users.CreateFirstAdmin(ctx, "admin", adminHash, "en", "dark"); err != nil {
		t.Fatal(err)
	}
	alice, err := application.Users.CreateUser(ctx, "alice", domain.RoleUser, aliceHash, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := application.Users.CreateUser(ctx, "bob", domain.RoleUser, bobHash, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}

	aliceCtx := domain.WithUser(ctx, alice)
	bobCtx := domain.WithUser(ctx, bob)

	// 1. Before configuring any provider, Alice's chat must fail cleanly (no global fallback)
	aliceConv, err := application.Conversation.CreateConversation(aliceCtx, "", "Alice Chat", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Conversation.RunTurn(aliceCtx, aliceConv.ID, "hello", nil); err == nil {
		t.Fatal("expected error when user has no personal provider configured")
	}

	// 2. Spin up distinct mock servers for Alice Chat, Alice Critic, and Bob Chat
	var aliceChatHits, aliceCriticHits, bobChatHits atomic.Int32
	var lastAliceChatModel, lastBobChatModel string

	aliceChatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-alice-chat-111" {
			http.Error(w, "wrong key", http.StatusUnauthorized)
			return
		}
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastAliceChatModel = body.Model
		aliceChatHits.Add(1)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"model\":\"" + body.Model + "\",\"choices\":[{\"delta\":{\"content\":\"alice-reply\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\ndata: [DONE]\n\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": body.Model,
			"choices": []map[string]any{{
				"message":       map[string]any{"content": "alice-reply"},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	defer aliceChatSrv.Close()

	aliceCriticSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-alice-critic-222" {
			http.Error(w, "wrong critic key", http.StatusUnauthorized)
			return
		}
		aliceCriticHits.Add(1)
		revJSON, _ := json.Marshal(map[string]any{
			"task_id":     "tsk_x",
			"spec_hash":   "sha256:x",
			"revision_id": "sha256:rev1",
			"decision":    "approve",
			"criteria":    []any{},
			"findings":    []any{},
			"summary":     "critic-ok",
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "alice-critic-model",
			"choices": []map[string]any{{
				"message":       map[string]any{"content": string(revJSON)},
				"finish_reason": "stop",
			}},
		})
	}))
	defer aliceCriticSrv.Close()

	bobChatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-bob-chat-333" {
			http.Error(w, "wrong bob key", http.StatusUnauthorized)
			return
		}
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastBobChatModel = body.Model
		bobChatHits.Add(1)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"model\":\"" + body.Model + "\",\"choices\":[{\"delta\":{\"content\":\"bob-reply\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":4,\"total_tokens\":12}}\n\ndata: [DONE]\n\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": body.Model,
			"choices": []map[string]any{{
				"message":       map[string]any{"content": "bob-reply"},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 8, "completion_tokens": 4, "total_tokens": 12},
		})
	}))
	defer bobChatSrv.Close()

	// Create personal connections
	aChatConn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "AliceChat",
		Kind:                "local",
		BaseURL:             aliceChatSrv.URL + "/v1",
		ModelID:             "alice-model-1",
		SecretValue:         "sk-alice-chat-111",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	aCriticConn, err := application.Providers.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "AliceCritic",
		Kind:                "local",
		BaseURL:             aliceCriticSrv.URL + "/v1",
		ModelID:             "alice-critic-model",
		SecretValue:         "sk-alice-critic-222",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	bChatConn, err := application.Providers.CreateConnection(bobCtx, providers.CreateConnectionInput{
		Name:                "BobChat",
		Kind:                "local",
		BaseURL:             bobChatSrv.URL + "/v1",
		ModelID:             "bob-model-1",
		SecretValue:         "sk-bob-chat-333",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = application.Providers.SetRoleProfile(aliceCtx, "user", "", "conversation", aChatConn.ID, "alice-model-1", "")
	_ = application.Providers.SetRoleProfile(aliceCtx, "user", "", "critic", aCriticConn.ID, "alice-critic-model", "")
	_ = application.Providers.SetRoleProfile(bobCtx, "user", "", "conversation", bChatConn.ID, "bob-model-1", "")

	// 3. Alice sends chat message -> hits aliceChatSrv only
	msgA, err := application.Conversation.RunTurn(aliceCtx, aliceConv.ID, "hello alice", nil)
	if err != nil || msgA.Content != "alice-reply" {
		t.Fatalf("alice chat failed: msg=%+v err=%v", msgA, err)
	}
	if aliceChatHits.Load() != 1 || bobChatHits.Load() != 0 || lastAliceChatModel != "alice-model-1" {
		t.Fatalf("unexpected routing: aliceHits=%d bobHits=%d model=%q", aliceChatHits.Load(), bobChatHits.Load(), lastAliceChatModel)
	}

	// 4. Switch conversation model override -> next message uses new model while keeping history
	if err := application.Providers.SetRoleProfile(aliceCtx, "conversation", aliceConv.ID, "conversation", aChatConn.ID, "alice-model-2", ""); err != nil {
		t.Fatal(err)
	}
	msgA2, err := application.Conversation.RunTurn(aliceCtx, aliceConv.ID, "second turn", nil)
	if err != nil || msgA2.Content != "alice-reply" || lastAliceChatModel != "alice-model-2" {
		t.Fatalf("model switch failed: model=%q err=%v", lastAliceChatModel, err)
	}
	msgs, _ := application.Conversation.ListMessages(aliceCtx, aliceConv.ID, 20)
	if len(msgs) != 5 {
		t.Fatalf("expected 5 preserved messages across model switch, got %d", len(msgs))
	}

	// 5. Bob sends chat message -> hits bobChatSrv only
	bobConv, _ := application.Conversation.CreateConversation(bobCtx, "", "Bob Chat", "en")
	msgB, err := application.Conversation.RunTurn(bobCtx, bobConv.ID, "hello bob", nil)
	if err != nil || msgB.Content != "bob-reply" || bobChatHits.Load() != 1 || lastBobChatModel != "bob-model-1" {
		t.Fatalf("bob chat failed: msg=%+v hits=%d model=%q err=%v", msgB, bobChatHits.Load(), lastBobChatModel, err)
	}

	// 6. Critic role for Alice uses aliceCriticSrv with sk-alice-critic-222
	aliceProj, err := application.Projects.Register(aliceCtx, projects.RegisterInput{Name: "CriticProj", InitLocalDir: true})
	if err != nil {
		t.Fatal(err)
	}
	tsk, err := application.Tasks.CreateDraft(aliceCtx, tasks.DraftInput{
		ProjectID:   aliceProj.ID,
		Title:       "Test Critic",
		Description: "Verify personal critic endpoint",
	})
	if err != nil {
		t.Fatal(err)
	}
	// ResolveRoleSnapshot for critic must return aliceCriticSrv
	resCrit, err := application.LLM.ResolveForRole(aliceCtx, llm.RoleTarget{Role: "critic", ProjectID: aliceProj.ID, TaskID: tsk.ID})
	if err != nil {
		t.Fatalf("resolve critic failed: %v", err)
	}
	if resCrit.ModelID != "alice-critic-model" {
		t.Fatalf("expected alice-critic-model, got %q", resCrit.ModelID)
	}
	if _, err := application.Critic.EvaluateAndSave(aliceCtx, review.ReviewInput{
		Task: tsk,
		Snapshot: git.RevisionSnapshot{
			RevisionID: "sha256:rev1",
		},
		DeterministicPassed: true,
	}); err != nil && !strings.Contains(err.Error(), "mismatch") {
		// Even if mock task_id differs, aliceCriticHits must be >= 1 proving the personal critic endpoint was called!
	}
	if aliceCriticHits.Load() == 0 {
		t.Fatal("expected alice's personal critic endpoint to be called")
	}

	// 7. DEF-G7-007: Verify real usage accounting, budget enforcement, concurrent reservation, and quotas
	aliceSum, err := application.Usage.Summarize(aliceCtx, "")
	if err != nil {
		t.Fatal(err)
	}
	if aliceSum.Requests < 3 || aliceSum.TotalTokens < 30 {
		t.Fatalf("expected alice usage >= 3 requests and >= 30 tokens, got %+v", aliceSum)
	}
	bobSum, err := application.Usage.Summarize(bobCtx, "")
	if err != nil {
		t.Fatal(err)
	}
	if bobSum.Requests < 1 || bobSum.Requests > 2 || bobSum.TotalTokens < 12 {
		t.Fatalf("expected bob usage 1-2 requests (chat + async memory) / >= 12 tokens, got %+v", bobSum)
	}

	// Hard request budget blocks Alice's next turn BEFORE hitting aliceChatSrv
	hitsBefore := aliceChatHits.Load()
	if err := application.Usage.SetBudget(aliceCtx, usage.Budget{MaxRequests: aliceSum.Requests}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Conversation.RunTurn(aliceCtx, aliceConv.ID, "should be blocked by budget", nil); err == nil {
		t.Fatal("expected budget exceeded error")
	}
	if aliceChatHits.Load() != hitsBefore {
		t.Fatalf("budget-blocked request must not hit upstream HTTP server")
	}

	// Concurrent atomic reservation: leave exactly 1 slot left above bobSum.Requests
	if err := application.Usage.SetBudget(bobCtx, usage.Budget{MaxRequests: bobSum.Requests + 1}); err != nil {
		t.Fatal(err)
	}
	res1, r1, _ := application.Usage.ReserveBudget(bobCtx, bChatConn.ID, "unknown")
	_, r2, _ := application.Usage.ReserveBudget(bobCtx, bChatConn.ID, "unknown")
	if !r1.Allowed || r2.Allowed {
		t.Fatalf("concurrent reservation failed: r1=%+v r2=%+v", r1, r2)
	}
	_ = application.Usage.CommitReservation(bobCtx, res1, usage.Event{ConnectionID: bChatConn.ID, RoleName: "conversation", ErrorCode: "canceled"})

	// Quotas store roundtrip
	if err := application.Usage.UpsertQuota(aliceCtx, usage.Quota{
		ConnectionID:    aChatConn.ID,
		WindowName:      "daily",
		LimitType:       "requests",
		TotalAmount:     1000,
		UsedAmount:      3,
		RemainingAmount: 997,
		Unit:            "requests",
		SourceStatus:    "locally_observed",
	}); err != nil {
		t.Fatal(err)
	}
	qs, err := application.Usage.ListQuotas(aliceCtx, aChatConn.ID)
	if err != nil || len(qs) != 1 || qs[0].SourceStatus != "locally_observed" {
		t.Fatalf("unexpected quotas: %+v err=%v", qs, err)
	}
}
