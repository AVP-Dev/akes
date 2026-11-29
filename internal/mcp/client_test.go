package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestMCPClient_RespectsAccessLevels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "ping", "description": "read-only ping"},
						{"name": "drop_db", "description": "mutating op"},
					},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"ok": true},
			})
		}
	}))
	defer srv.Close()

	client, err := NewClient(ServerConfig{
		Name:              "test",
		URL:               srv.URL,
		AllowLocalNetwork: true,
		ReadOnlyTools:     map[string]bool{"ping": true},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	n, err := RegisterTools(context.Background(), reg, client)
	if err != nil || n != 2 {
		t.Fatalf("RegisterTools: n=%d err=%v", n, err)
	}

	// Only allowlisted read-only tool is in AccessRead; mutating tool must NOT be in AccessRead.
	readDefs := reg.DefinitionsForAccess(domain.AccessRead)
	if len(readDefs) != 1 || readDefs[0].Function.Name != "mcp.test.ping" {
		t.Fatalf("expected only mcp.test.ping in AccessRead, got %+v", readDefs)
	}
	execDefs := reg.DefinitionsForAccess(domain.AccessExecute)
	if len(execDefs) != 1 || execDefs[0].Function.Name != "mcp.test.drop_db" {
		t.Fatalf("expected mcp.test.drop_db in AccessExecute, got %+v", execDefs)
	}

	res := reg.Execute(context.Background(), "mcp.test.ping", `{}`)
	if res.Error != "" {
		t.Fatalf("call ping failed: %s", res.Error)
	}
}
