package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func setupProvidersTest(t *testing.T) (*Store, *users.Store, *domain.User, *domain.User) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	vault, err := security.OpenOrCreateVault(filepath.Join(dir, "akes.master.key"))
	if err != nil {
		t.Fatal(err)
	}
	us := users.NewStore(st)
	hash, _ := security.HashPassword("test-passphrase-15-chars")
	u1, err := us.CreateFirstAdmin(context.Background(), "alice", hash, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := us.CreateUser(context.Background(), "bob", domain.RoleUser, hash, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(st, vault, security.NewRedactor()), us, u1, u2
}

func TestTwoConnectionsSameProviderAndCrossUserIsolation(t *testing.T) {
	ps, _, u1, u2 := setupProvidersTest(t)
	ctx1 := domain.WithUser(context.Background(), u1)
	ctx2 := domain.WithUser(context.Background(), u2)

	// Two connections of the same provider (openai) with different keys
	k1Val := "synth-alice-personal-123"
	k2Val := "synth-alice-work-456"
	k1Rot := "synth-alice-rotated-789"
	c1, err := ps.CreateConnection(ctx1, CreateConnectionInput{
		Name:           "OpenAI Personal",
		Kind:           "cloud_api",
		ProviderPreset: "openai",
		BaseURL:        "https://api.openai.com/v1",
		ModelID:        "gpt-4o-mini",
		SecretValue:    k1Val,
	})
	if err != nil {
		t.Fatalf("CreateConnection c1: %v", err)
	}
	c2, err := ps.CreateConnection(ctx1, CreateConnectionInput{
		Name:           "OpenAI Work",
		Kind:           "cloud_api",
		ProviderPreset: "openai",
		BaseURL:        "https://api.openai.com/v1",
		ModelID:        "gpt-4o",
		SecretValue:    k2Val,
	})
	if err != nil {
		t.Fatalf("CreateConnection c2: %v", err)
	}

	k1, err := ps.ResolveAPIKey(ctx1, c1)
	if err != nil || k1 != k1Val {
		t.Fatalf("unexpected k1: %q err=%v", k1, err)
	}
	k2, err := ps.ResolveAPIKey(ctx1, c2)
	if err != nil || k2 != k2Val {
		t.Fatalf("unexpected k2: %q err=%v", k2, err)
	}

	// Bob cannot see or delete Alice's connections
	list2, err := ps.ListConnections(ctx2)
	if err != nil || len(list2) != 0 {
		t.Fatalf("expected 0 connections for bob, got %d err=%v", len(list2), err)
	}
	if _, err := ps.GetConnection(ctx2, c1.ID); err == nil {
		t.Fatal("expected bob to be denied access to alice's connection")
	}
	if _, err := ps.DeleteConnection(ctx2, c1.ID); err == nil {
		t.Fatal("expected bob to be denied deleting alice's connection")
	}

	// Rotate credential on c1
	if err := ps.RotateCredential(ctx1, c1.ID, "", k1Rot); err != nil {
		t.Fatalf("RotateCredential: %v", err)
	}
	c1Updated, _ := ps.GetConnection(ctx1, c1.ID)
	k1New, _ := ps.ResolveAPIKey(ctx1, c1Updated)
	if k1New != k1Rot {
		t.Fatalf("expected rotated key, got %q", k1New)
	}
}

func TestTemperatureSamplingIsOptInPerProviderConnection(t *testing.T) {
	ps, _, u1, _ := setupProvidersTest(t)
	ctx := domain.WithUser(context.Background(), u1)
	base := CreateConnectionInput{Name: "Default temperature", Kind: "cloud_api", BaseURL: "https://api.example.test/v1", ModelID: "model-a"}
	withoutSampling, err := ps.CreateConnection(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if withoutSampling.UseTemperature {
		t.Fatal("new provider connection should omit temperature unless explicitly enabled")
	}
	temperature := 0.7
	base.Name = "Explicit temperature"
	base.ModelID = "model-b"
	base.Temperature = &temperature
	base.UseTemperature = true
	withSampling, err := ps.CreateConnection(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !withSampling.UseTemperature || withSampling.Temperature != temperature {
		t.Fatalf("explicit provider sampling settings were not saved: enabled=%t temperature=%v", withSampling.UseTemperature, withSampling.Temperature)
	}
	updated, err := ps.UpdateConnection(ctx, withSampling.ID, UpdateConnectionInput{Name: withSampling.Name, BaseURL: withSampling.BaseURL, ModelID: "model-c"})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UseTemperature || updated.Temperature != temperature {
		t.Fatal("an unrelated provider update unexpectedly changed temperature settings")
	}
	disable := false
	updated, err = ps.UpdateConnection(ctx, updated.ID, UpdateConnectionInput{UseTemperature: &disable})
	if err != nil {
		t.Fatal(err)
	}
	if updated.UseTemperature {
		t.Fatal("provider temperature sampling could not be disabled")
	}
}

func TestLocalEndpointCheckAndRoleHierarchy(t *testing.T) {
	ps, _, u1, _ := setupProvidersTest(t)
	ctx := domain.WithUser(context.Background(), u1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{{"id": "qwen2.5-coder:14b"}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	localConn, err := ps.CreateConnection(ctx, CreateConnectionInput{
		Name:                "Local Ollama",
		Kind:                "local",
		ProviderPreset:      "ollama",
		BaseURL:             srv.URL + "/v1",
		ModelID:             "qwen2.5-coder:14b",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("CreateConnection local: %v", err)
	}

	checked, models, err := ps.CheckConnection(ctx, localConn.ID)
	if err != nil {
		t.Fatalf("CheckConnection local: %v", err)
	}
	if checked.Status != "available" || !checked.ModelVerified || len(models) != 1 {
		t.Fatalf("unexpected checked local connection: %+v models=%v", checked, models)
	}

	// Role hierarchy: Task -> Conversation -> Project -> User
	_ = ps.SetRoleProfile(ctx, "user", "", "conversation", localConn.ID, "user-default-model", "")
	_ = ps.SetRoleProfile(ctx, "project", "prj_1", "conversation", localConn.ID, "proj-model", "")
	_ = ps.SetRoleProfile(ctx, "conversation", "conv_1", "conversation", localConn.ID, "conv-model", "")
	_ = ps.SetRoleProfile(ctx, "task", "tsk_1", "conversation", localConn.ID, "task-model", "")

	rp, ok, err := ps.ResolveEffectiveRole(ctx, "conversation", "prj_1", "conv_1", "tsk_1")
	if err != nil || !ok || rp.ModelID != "task-model" {
		t.Fatalf("expected task-model, got %+v ok=%v err=%v", rp, ok, err)
	}
	rp, ok, _ = ps.ResolveEffectiveRole(ctx, "conversation", "prj_1", "conv_1", "")
	if !ok || rp.ModelID != "conv-model" {
		t.Fatalf("expected conv-model, got %+v", rp)
	}
	rp, ok, _ = ps.ResolveEffectiveRole(ctx, "conversation", "prj_1", "", "")
	if !ok || rp.ModelID != "proj-model" {
		t.Fatalf("expected proj-model, got %+v", rp)
	}
	rp, ok, _ = ps.ResolveEffectiveRole(ctx, "conversation", "", "", "")
	if !ok || rp.ModelID != "user-default-model" {
		t.Fatalf("expected user-default-model, got %+v", rp)
	}

	// Delete connection clears dependent role_profiles and reports count
	cleared, err := ps.DeleteConnection(ctx, localConn.ID)
	if err != nil || cleared != 4 {
		t.Fatalf("expected 4 cleared profiles, got %d err=%v", cleared, err)
	}
}

func TestCleanInstallNoDefaultProvider(t *testing.T) {
	cfg := config.Default()
	if cfg.LLM.Chat.BaseURL != "" || cfg.LLM.Chat.ModelID != "" || cfg.LLM.Chat.APIKeyEnv != "" {
		t.Fatalf("clean install config.Default() must not pre-activate any provider, got %+v", cfg.LLM.Chat)
	}
}

func TestCheckConnectionCatalogFreeAndPaid(t *testing.T) {
	ps, _, u1, _ := setupProvidersTest(t)
	ctx := domain.WithUser(context.Background(), u1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[
				{"id":"meta-llama/llama-3.3-70b-instruct:free","name":"Llama 3.3 (free)","context_length":131072,"pricing":{"prompt":"0","completion":"0"}},
				{"id":"openai/gpt-4o-mini","name":"GPT-4o mini","context_length":128000,"pricing":{"prompt":"0.00000015","completion":"0.0000006"}},
				{"id":"custom-no-price","name":"Custom"}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	conn, err := ps.CreateConnection(ctx, CreateConnectionInput{
		Name:                "Router Test",
		Kind:                "local",
		ProviderPreset:      "openrouter",
		BaseURL:             srv.URL + "/v1",
		ModelID:             "openai/gpt-4o-mini",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	checked, catalog, err := ps.CheckConnectionCatalog(ctx, conn.ID)
	if err != nil {
		t.Fatalf("CheckConnectionCatalog: %v", err)
	}
	if !checked.ModelVerified || len(catalog) != 3 {
		t.Fatalf("unexpected catalog result: verified=%v len=%d", checked.ModelVerified, len(catalog))
	}
	if catalog[0].IsFree == nil || !*catalog[0].IsFree || !catalog[0].PricingKnown {
		t.Fatalf("expected first model free, got %+v", catalog[0])
	}
	if catalog[1].IsFree == nil || *catalog[1].IsFree || !catalog[1].PricingKnown || catalog[1].PromptPrice != "$0.15/1M" {
		t.Fatalf("expected second model paid $0.15/1M, got %+v", catalog[1])
	}
	if catalog[2].PricingKnown || catalog[2].IsFree == nil || !*catalog[2].IsFree {
		t.Fatalf("expected local model with no pricing to default IsFree=true, PricingKnown=false, got %+v", catalog[2])
	}
	if _, ok := FindPreset("openrouter"); !ok {
		t.Fatal("expected openrouter preset")
	}
	if _, ok := FindPreset("tokenrouter"); !ok {
		t.Fatal("expected tokenrouter preset")
	}

	if err := ps.SaveProviderCatalog(ctx, conn.ID, catalog); err != nil {
		t.Fatalf("SaveProviderCatalog: %v", err)
	}
	persisted, upd, err := ps.ListProviderCatalog(ctx, conn.ID)
	if err != nil || upd == "" || len(persisted) != 3 {
		t.Fatalf("ListProviderCatalog: len=%d upd=%q err=%v", len(persisted), upd, err)
	}
	// Removed model disappears from provider_models on subsequent sync
	if err := ps.SaveProviderCatalog(ctx, conn.ID, catalog[:2]); err != nil {
		t.Fatalf("SaveProviderCatalog shrink: %v", err)
	}
	persisted2, _, _ := ps.ListProviderCatalog(ctx, conn.ID)
	if len(persisted2) != 2 {
		t.Fatalf("expected disappeared model removed, got %d", len(persisted2))
	}
	if got := ps.EffectiveContextLimit(ctx, conn, "openai/gpt-4o-mini"); got != 128000 {
		t.Fatalf("EffectiveContextLimit(model) = %d, want catalog 128000", got)
	}
	if got := ps.EffectiveContextLimit(ctx, conn, "unknown-model"); got != conn.ContextLimit {
		t.Fatalf("EffectiveContextLimit(unknown) = %d, want connection limit %d", got, conn.ContextLimit)
	}

	// Optional user rules profile defaults to disabled
	rules, err := ps.GetUserRules(ctx)
	if err != nil || rules.Enabled || rules.RulesText != "" {
		t.Fatalf("expected default user rules disabled and empty, got %+v err=%v", rules, err)
	}
	if err := ps.SaveUserRules(ctx, true, "Always run tests.", "agent-starter-kit"); err != nil {
		t.Fatalf("SaveUserRules: %v", err)
	}
	rules, err = ps.GetUserRules(ctx)
	if err != nil || !rules.Enabled || rules.RulesText != "Always run tests." || rules.PresetName != "agent-starter-kit" {
		t.Fatalf("unexpected saved user rules: %+v err=%v", rules, err)
	}
}

func TestCheckConnectionCatalogContextLimitAliases(t *testing.T) {
	ps, _, u1, _ := setupProvidersTest(t)
	ctx := domain.WithUser(context.Background(), u1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[
				{"id":"grok-test","max_model_len":256000},
				{"id":"win-test","context_window":131072}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	conn, err := ps.CreateConnection(ctx, CreateConnectionInput{
		Name:                "Alias Test",
		Kind:                "local",
		BaseURL:             srv.URL + "/v1",
		ModelID:             "grok-test",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	_, catalog, err := ps.CheckConnectionCatalog(ctx, conn.ID)
	if err != nil {
		t.Fatalf("CheckConnectionCatalog: %v", err)
	}
	if len(catalog) != 2 || catalog[0].ContextLength != 256000 || catalog[1].ContextLength != 131072 {
		t.Fatalf("expected alias limits 256000/131072, got %+v", catalog)
	}
	limit, source := ps.ResolveContextLimit(ctx, conn, "grok-test")
	if limit != 256000 || source != ContextLimitSourceCatalog {
		t.Fatalf("catalog check must persist limits for resolution: got %d/%s", limit, source)
	}
}
