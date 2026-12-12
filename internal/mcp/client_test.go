package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
						{"name": "ping", "description": "read-only ping", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
						{"name": "drop_db", "description": "mutating op", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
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

func TestMCPRegisterTools_MissingInputSchemaDefaultsToEmptyObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/list" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "bad", "description": "missing schema"},
					},
				},
			})
		}
	}))
	defer srv.Close()

	client, err := NewClient(ServerConfig{Name: "test", URL: srv.URL, AllowLocalNetwork: true})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	n, err := RegisterTools(context.Background(), reg, client)
	if err != nil || n != 1 {
		t.Fatalf("RegisterTools with missing inputSchema: n=%d err=%v", n, err)
	}
	defs := reg.DefinitionsForAccess(domain.AccessExecute)
	if len(defs) != 1 || defs[0].Function.Name != "mcp.test.bad" {
		t.Fatalf("expected sanitized mcp.test.bad registration, got %+v", defs)
	}
	if typ, _ := defs[0].Function.Parameters["type"].(string); typ != "object" {
		t.Fatalf("missing inputSchema must default to an object schema, got %#v", defs[0].Function.Parameters)
	}
}

func TestMCPRegisterTools_NullConstraintSchemaSanitized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/list" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "bad", "description": "invalid schema", "inputSchema": map[string]any{"type": "object", "required": nil}},
					},
				},
			})
		}
	}))
	defer srv.Close()

	client, err := NewClient(ServerConfig{Name: "test", URL: srv.URL, AllowLocalNetwork: true})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	n, err := RegisterTools(context.Background(), reg, client)
	if err != nil || n != 1 {
		t.Fatalf("RegisterTools with null constraint: n=%d err=%v", n, err)
	}
	defs := reg.DefinitionsForAccess(domain.AccessExecute)
	if len(defs) != 1 {
		t.Fatalf("expected one sanitized definition, got %+v", defs)
	}
	if _, exists := defs[0].Function.Parameters["required"]; exists {
		t.Fatalf("null required must be dropped during sanitization, got %#v", defs[0].Function.Parameters)
	}
}

func TestMCPStdioHelper(t *testing.T) {
	if os.Getenv("GO_WANT_MCP_STDIO_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req rpcRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		if req.ID == 0 {
			continue // notification
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "echo", "description": "echo", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			result = map[string]any{"echoed": true}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	os.Exit(0)
}

func TestMCPClient_StdioTransport(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(ServerConfig{
		Name:          "stdio_test",
		Command:       exe,
		Args:          []string{"-test.run=TestMCPStdioHelper"},
		Env:           map[string]string{"GO_WANT_MCP_STDIO_HELPER": "1"},
		ReadOnlyTools: map[string]bool{"echo": true},
	})
	if err != nil {
		t.Fatalf("NewClient stdio: %v", err)
	}
	defer func() { _ = client.Close() }()

	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	n, err := RegisterTools(context.Background(), reg, client)
	if err != nil || n != 1 {
		t.Fatalf("RegisterTools stdio: n=%d err=%v", n, err)
	}
	res := reg.Execute(context.Background(), "mcp.stdio_test.echo", `{}`)
	if !res.OK || res.Error != "" {
		t.Fatalf("stdio tool call failed: %+v", res)
	}
}
