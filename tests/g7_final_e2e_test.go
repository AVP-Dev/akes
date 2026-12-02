package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestG7FinalWizardAsyncSupervisorMemoryAndEditE2E(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}

	var supHits, memHits atomic.Int32
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-sup-111" {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		supHits.Add(1)
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"model\":\"sup-model\",\"choices\":[{\"delta\":{\"content\":\"supervisor-ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":4,\"total_tokens\":12}}\n\ndata: [DONE]\n\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "sup-model",
			"choices": []map[string]any{{"message": map[string]any{"content": "supervisor-ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 4, "total_tokens": 12},
		})
	}))
	defer supSrv.Close()

	memSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-mem-222" {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		memHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mem-model",
			"choices": []map[string]any{{"message": map[string]any{"content": "[]"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
		})
	}))
	defer memSrv.Close()

	application, err := app.New(cfg, filepath.Join(dir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ts := httptest.NewServer(application.Web.Handler())
	defer ts.Close()

	cli := newClient(t)
	bootTok, err := os.ReadFile(filepath.Join(dir, ".akes.bootstrap.token"))
	if err != nil {
		t.Fatal(err)
	}
	adminPass := "admin-wizard-secret-15"
	resp, err := cli.PostForm(ts.URL+"/setup", url.Values{
		"bootstrap_token":  {strings.TrimSpace(string(bootTok))},
		"username":         {"admin"},
		"password":         {adminPass},
		"password_confirm": {adminPass},
	})
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup failed: %v %v", resp, err)
	}
	_ = resp.Body.Close()

	// Verify Setup Wizard steps 2..6 render and work
	wPage, _ := cli.Get(ts.URL + "/onboarding?step=2")
	wBody, _ := io.ReadAll(wPage.Body)
	_ = wPage.Body.Close()
	hasWizardStep2 := strings.Contains(string(wBody), "Setup Wizard — Step 2 of 6") || strings.Contains(string(wBody), "Мастер настройки — Шаг 2 из 6")
	if wPage.StatusCode != http.StatusOK || !hasWizardStep2 {
		t.Fatalf("expected Setup Wizard step 2, got status=%d", wPage.StatusCode)
	}
	csrfTok := extractCSRF(t, wBody)

	// Create Supervisor connection via Wizard Step 2
	cr, err := cli.PostForm(ts.URL+"/providers", url.Values{
		"csrf_token":      {csrfTok},
		"name":            {"SupConn"},
		"kind":            {"local"},
		"provider_preset": {"custom_local"},
		"base_url":        {supSrv.URL},
		"model_id":        {"sup-model"},
		"api_key":         {"sk-sup-111"},
		"next":            {"/onboarding?step=3"},
	})
	if err != nil || cr.StatusCode != http.StatusSeeOther {
		t.Fatalf("wizard create provider failed: %v %v", cr, err)
	}
	_ = cr.Body.Close()

	adminUser, _ := application.Users.GetByUsername(context.Background(), "admin")
	adminCtx := domain.WithUser(context.Background(), adminUser)
	conns, _ := application.Providers.ListConnections(adminCtx)
	if len(conns) != 1 {
		t.Fatalf("expected 1 connection, got %d", len(conns))
	}

	// Edit connection via POST /providers/{id}/update (preserving encrypted vault secret!)
	up, err := cli.PostForm(ts.URL+"/providers/"+conns[0].ID+"/update", url.Values{
		"csrf_token":            {csrfTok},
		"name":                  {"SupConnRenamed"},
		"base_url":              {supSrv.URL},
		"model_id":              {"sup-model"},
		"auth_mode":             {"vault_secret"},
		"allow_private_network": {"1"},
	})
	if err != nil || up.StatusCode != http.StatusSeeOther {
		t.Fatalf("update provider failed: %v %v", up, err)
	}
	_ = up.Body.Close()

	// Create Memory connection and assign Supervisor + Memory role profiles
	memConn, err := application.Providers.CreateConnection(adminCtx, providers.CreateConnectionInput{
		Name:                "MemConn",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             memSrv.URL,
		ModelID:             "mem-model",
		SecretValue:         "sk-mem-222",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(adminCtx, "user", "", "supervisor", conns[0].ID, "sup-model", ""); err != nil {
		t.Fatal(err)
	}
	if err := application.Providers.SetRoleProfile(adminCtx, "user", "", "memory", memConn.ID, "mem-model", ""); err != nil {
		t.Fatal(err)
	}

	// Project-bound conversation uses Supervisor profile + triggers background ProposeFromTurn via async=1!
	proj, err := application.Projects.Register(adminCtx, projects.RegisterInput{Name: "SupProj", InitLocalDir: true})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := application.Conversation.CreateConversation(adminCtx, proj.ID, "Sup Chat", "en")
	if err != nil {
		t.Fatal(err)
	}

	msgResp, err := cli.PostForm(ts.URL+"/api/conversations/"+conv.ID+"/messages", url.Values{
		"csrf_token": {csrfTok},
		"content":    {"hello supervisor"},
		"async":      {"1"},
	})
	if err != nil || msgResp.StatusCode != http.StatusAccepted {
		t.Fatalf("async chat failed: %v %v", msgResp, err)
	}
	_ = msgResp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if supHits.Load() >= 1 && memHits.Load() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if supHits.Load() == 0 {
		t.Fatal("expected async project-bound chat to invoke Supervisor profile")
	}
	if memHits.Load() == 0 {
		t.Fatal("expected background ProposeFromTurn to invoke user's Memory profile with preserved user_id")
	}

	// Verify cross-process auth_version bump on UpdatePassword
	_, verBefore, err := application.Users.GetAuthState(context.Background(), adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	newHash, _ := security.HashPassword("admin-new-secret-15")
	if err := application.Users.UpdatePassword(context.Background(), adminUser.ID, newHash, false); err != nil {
		t.Fatal(err)
	}
	_, verAfter, err := application.Users.GetAuthState(context.Background(), adminUser.ID)
	if err != nil || verAfter <= verBefore {
		t.Fatalf("expected auth_version increment on UpdatePassword: before=%d after=%d err=%v", verBefore, verAfter, err)
	}
}
