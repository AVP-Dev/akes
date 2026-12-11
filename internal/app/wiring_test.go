package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providers"
)

func TestAppWiring_FallbacksAndLifecycle(t *testing.T) {
	a := newTestApp(t)
	a.Config.Execution.AllowedLocalEndpoints = []string{"127.0.0.1"}
	ctx := pipelineUser(t, a, "wiring-user")

	c1, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Primary Local", Kind: "local", ProviderPreset: "custom_local", Protocol: "openai-compatible",
		BaseURL: "http://127.0.0.1:11434/v1", ModelID: "m1", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Backup Local", Kind: "local", ProviderPreset: "custom_local", Protocol: "openai-compatible",
		BaseURL: "http://127.0.0.1:11435/v1", ModelID: "m2", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	fbs := a.ResolveRoleFallbacks(ctx, llm.RoleTarget{Role: "conversation"}, llm.ResolvedProvider{ConnectionID: c1.ID})
	if len(fbs) != 1 || fbs[0].ConnectionID != c2.ID {
		t.Fatalf("expected 1 fallback (%s), got %+v", c2.ID, fbs)
	}

	// Local-only mode must filter out non-local fallback connections.
	cCloud, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Cloud", Kind: "cloud_api", ProviderPreset: "openai", Protocol: "openai-compatible",
		BaseURL: "https://api.openai.com/v1", SecretValue: "sk-test-secret", ModelID: "gpt-4o-mini",
	})
	if err != nil {
		t.Fatal(err)
	}
	localCtx := capabilities.Local(ctx)
	localFBs := a.ResolveRoleFallbacks(localCtx, llm.RoleTarget{Role: "conversation"}, llm.ResolvedProvider{ConnectionID: c1.ID})
	for _, fb := range localFBs {
		if fb.ConnectionID == cCloud.ID {
			t.Fatalf("cloud fallback %s leaked into local-only mode", cCloud.ID)
		}
	}
}

func TestAppWiring_MCPStartupDiscovery(t *testing.T) {
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"tools": []map[string]any{
					{"name": "echo", "description": "read echo", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
					{"name": "write_file", "description": "mutating", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
				},
			},
		})
	}))
	defer mcpSrv.Close()

	cfg := config.Default()
	dir := t.TempDir()
	cfg.Storage.DataDir = dir
	cfg.Storage.DBPath = dir + "/akes.db"
	cfg.Storage.AttachmentsDir = dir + "/att"
	cfg.Storage.RepositoriesDir = dir + "/repos"
	cfg.Storage.WorkspacesDir = dir + "/ws"
	cfg.Storage.ArtifactsDir = dir + "/art"
	cfg.Storage.LogsDir = dir + "/logs"
	cfg.Storage.BackupsDir = dir + "/bak"
	cfg.MCP.Servers = []config.MCPServerConfig{{
		Name:              "demo",
		URL:               mcpSrv.URL,
		ReadOnlyTools:     []string{"echo"},
		AllowLocalNetwork: true,
	}}

	a, err := New(cfg, dir+"/akes.yaml")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.Start(runCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	a.WaitMCP()

	var sawEcho, sawWriteInRead bool
	for _, d := range a.Registry.DefinitionsForAccess(domain.AccessRead) {
		if d.Function.Name == "mcp.demo.echo" {
			sawEcho = true
		}
		if d.Function.Name == "mcp.demo.write_file" {
			sawWriteInRead = true
		}
	}
	if !sawEcho || sawWriteInRead {
		t.Fatalf("unexpected MCP access levels: sawEcho=%v sawWriteInRead=%v", sawEcho, sawWriteInRead)
	}
}
