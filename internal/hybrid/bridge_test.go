package hybrid

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

func setupTestBridgeStore(t *testing.T) (*storage.Store, string, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "akes.db")
	store, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now().UTC().Format(time.RFC3339Nano)
	aliceID := "usr_alice"
	bobID := "usr_bob"
	for _, u := range []struct {
		id, name string
		role     domain.UserRole
	}{
		{aliceID, "alice", domain.RoleAdmin},
		{bobID, "bob", domain.RoleUser},
	} {
		_, err := store.DB().Exec(
			`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
			 VALUES (?, ?, ?, 'active', 'hash', 0, 'en', 'dark', ?, ?)`,
			u.id, u.name, string(u.role), now, now,
		)
		if err != nil {
			t.Fatalf("insert test user %s: %v", u.name, err)
		}
	}
	return store, aliceID, bobID
}

func TestBridgeAgentZeroTrustDefaultsAndConfinement(t *testing.T) {
	ctx := context.Background()

	// Default config has zero capabilities -> everything fails closed.
	defaultAgent, err := NewBridgeAgent(AgentConfig{
		ServerURL:   "https://remote.example.com",
		BridgeToken: TokenPrefix + strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatalf("NewBridgeAgent defaults: %v", err)
	}
	for _, op := range []CapabilityRequest{
		{Operation: "fs.list", RootAlias: "work"},
		{Operation: "fs.read", RootAlias: "work", RelPath: "a.txt"},
		{Operation: "fs.write", RootAlias: "work", RelPath: "a.txt", Content: "hi"},
		{Operation: "cli.exec", Command: "echo", CwdAlias: "work"},
	} {
		resp := defaultAgent.ExecuteRequest(ctx, op)
		if resp.OK || !strings.Contains(resp.Error, "disabled") {
			t.Fatalf("expected default capability disabled for %s, got %+v", op.Operation, resp)
		}
	}

	// Build a local workspace + outside dir + symlink inside workspace + sensitive files inside workspace.
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hello-client"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".ssh", "id_rsa"), []byte("PRIVATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".akes.master.key"), []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(ws, "escape_link.txt"))

	// Nil ConfirmFunc must fail closed on write and cli.exec even when capabilities are enabled!
	nilConfirmAgent, err := NewBridgeAgent(AgentConfig{
		ServerURL:       "https://remote.example.com",
		BridgeToken:     TokenPrefix + strings.Repeat("b", 64),
		Capabilities:    CapabilitySet{FSRead: true, FSWrite: true, CLIExec: true},
		Roots:           map[string]string{"work": ws},
		AllowedCommands: []string{"echo"},
		ConfirmFunc:     nil,
	})
	if err != nil {
		t.Fatalf("NewBridgeAgent nil confirm: %v", err)
	}
	if r := nilConfirmAgent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "fs.write", RootAlias: "work", RelPath: "pwn.txt", Content: "x",
	}); r.OK || !r.RequiresApproval {
		t.Fatalf("expected fail-closed RequiresApproval on nil ConfirmFunc write, got %+v", r)
	}
	if r := nilConfirmAgent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "cli.exec", Command: "echo", Args: []string{"hi"}, CwdAlias: "work",
	}); r.OK || !r.RequiresApproval {
		t.Fatalf("expected fail-closed RequiresApproval on nil ConfirmFunc exec, got %+v", r)
	}

	// Shell interpreter in AllowedCommands is rejected at construction time.
	if _, err := NewBridgeAgent(AgentConfig{
		ServerURL:       "https://remote.example.com",
		BridgeToken:     TokenPrefix + strings.Repeat("c", 64),
		Capabilities:    CapabilitySet{CLIExec: true},
		Roots:           map[string]string{"work": ws},
		AllowedCommands: []string{"bash"},
	}); !errors.Is(err, ErrCommandDenied) {
		t.Fatalf("expected shell interpreter bash rejected, got %v", err)
	}

	// Confinement, sensitive paths, symlinks, denied writes, and approved operations.
	var allowGate atomic.Bool
	allowGate.Store(false)
	agent, err := NewBridgeAgent(AgentConfig{
		ServerURL:       "https://remote.example.com",
		BridgeToken:     TokenPrefix + strings.Repeat("d", 64),
		Capabilities:    CapabilitySet{FSRead: true, FSWrite: true, CLIExec: true},
		Roots:           map[string]string{"work": ws},
		AllowedCommands: []string{"echo"},
		ConfirmFunc: func(ctx context.Context, req CapabilityRequest) (bool, error) {
			return allowGate.Load(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Adversary checks: traversal, absolute path, unknown root, symlink escape, sensitive files.
	for _, bad := range []CapabilityRequest{
		{Operation: "fs.read", RootAlias: "other", RelPath: "hello.txt"},
		{Operation: "fs.read", RootAlias: "work", RelPath: "../outside/secret.txt"},
		{Operation: "fs.read", RootAlias: "work", RelPath: "/etc/passwd"},
		{Operation: "fs.read", RootAlias: "work", RelPath: "escape_link.txt"},
		{Operation: "fs.read", RootAlias: "work", RelPath: ".ssh/id_rsa"},
		{Operation: "fs.read", RootAlias: "work", RelPath: ".akes.master.key"},
	} {
		if r := agent.ExecuteRequest(ctx, bad); r.OK {
			t.Fatalf("expected security rejection for %+v, got OK: %+v", bad, r)
		}
	}

	// fs.list hides sensitive files inside root.
	listResp := agent.ExecuteRequest(ctx, CapabilityRequest{Operation: "fs.list", RootAlias: "work"})
	if !listResp.OK {
		t.Fatalf("fs.list failed: %+v", listResp)
	}
	listOut := listResp.Output.(map[string]any)
	rawEntries, _ := listOut["entries"]
	if strings.Contains(stringMustJSON(rawEntries), ".ssh") || strings.Contains(stringMustJSON(rawEntries), ".akes.master.key") {
		t.Fatalf("sensitive entries leaked in fs.list: %v", rawEntries)
	}

	// Denied confirmation prevents local write & command execution.
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "fs.write", RootAlias: "work", RelPath: "denied.txt", Content: "nope",
	}); r.OK {
		t.Fatal("expected write denied when Confirmation Gate returns false")
	}
	if _, err := os.Stat(filepath.Join(ws, "denied.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied file must not exist, got %v", err)
	}

	// Approved confirmation allows confined write, read, and allowlisted command.
	allowGate.Store(true)
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "fs.write", RootAlias: "work", RelPath: "sub/ok.txt", Content: "verified-hybrid", Reason: "save report",
	}); !r.OK {
		t.Fatalf("approved write failed: %+v", r)
	}
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "fs.read", RootAlias: "work", RelPath: "sub/ok.txt",
	}); !r.OK || !strings.Contains(stringMustJSON(r.Output), "verified-hybrid") {
		t.Fatalf("read back failed: %+v", r)
	}
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "cli.exec", Command: "echo", Args: []string{"hybrid-exec-ok"}, CwdAlias: "work", Reason: "verify tool",
	}); !r.OK || !strings.Contains(stringMustJSON(r.Output), "hybrid-exec-ok") {
		t.Fatalf("approved allowlisted cli.exec failed: %+v", r)
	}

	// Argument referencing sensitive path or traversal still denied even when approved.
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "cli.exec", Command: "echo", Args: []string{"../.ssh/id_rsa"}, CwdAlias: "work",
	}); r.OK {
		t.Fatalf("expected path-traversal arg rejected in cli.exec: %+v", r)
	}

	// Live toggle disabling CLIExec takes effect immediately.
	agent.SetCapabilities(CapabilitySet{FSRead: true, FSWrite: false, CLIExec: false})
	if r := agent.ExecuteRequest(ctx, CapabilityRequest{
		Operation: "cli.exec", Command: "echo", Args: []string{"blocked-now"}, CwdAlias: "work",
	}); r.OK || !strings.Contains(r.Error, "disabled") {
		t.Fatalf("expected cli.exec rejected immediately after local toggle off, got %+v", r)
	}
}

func TestDialWebSocketRejectsRemotePlaintextWS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := DialWebSocket(ctx, "ws://akes.remote.example.com/api/client/bridge", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "wss://") {
		t.Fatalf("expected wss:// enforcement error for remote host, got %v", err)
	}
}

func TestBridgeManagerEndToEndIsolationIntersectionAndRevocation(t *testing.T) {
	store, aliceID, bobID := setupTestBridgeStore(t)
	mgr := NewBridgeManager(store, security.NewRedactor())
	defer mgr.Close()

	srv := httptest.NewServer(http.HandlerFunc(mgr.ServeBridgeWS))
	defer srv.Close()

	// 1. Pair Alice's bridge permitting ONLY fs_read + fs_write (NOT cli_exec).
	bridge, token, err := mgr.PairBridge(context.Background(), aliceID, "Alice Laptop", CapabilitySet{
		FSRead:  true,
		FSWrite: true,
		CLIExec: false,
	})
	if err != nil {
		t.Fatalf("PairBridge: %v", err)
	}

	// Verify DB stores SHA-256 hash, never raw token.
	var storedHash string
	if err := store.DB().QueryRow(`SELECT token_hash FROM client_bridges WHERE id = ?`, bridge.ID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == token || len(storedHash) != 64 {
		t.Fatalf("expected 64-hex token_hash in SQLite, got %q", storedHash)
	}

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "note.txt"), []byte("alice-local-note"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Connect client enabling ONLY fs_read (even though server allowed fs_write, client keeps fs_write=false!).
	agent, err := NewBridgeAgent(AgentConfig{
		ServerURL:    srv.URL,
		BridgeToken:  token,
		ClientName:   "MacBook-Pro",
		Capabilities: CapabilitySet{FSRead: true, FSWrite: false, CLIExec: true}, // cli_exec requested by client, denied by server intersection!
		Roots:        map[string]string{"docs": ws},
		ConfirmFunc: func(ctx context.Context, req CapabilityRequest) (bool, error) {
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	agentCtx, agentCancel := context.WithCancel(context.Background())
	defer agentCancel()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx)
	}()

	// Wait briefly until bridge registers as connected.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := mgr.ListBridges(context.Background(), aliceID)
		if len(list) == 1 && list[0].Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Cross-user isolation: Bob CANNOT see, invoke, or revoke Alice's bridge!
	bobList, err := mgr.ListBridges(context.Background(), bobID)
	if err != nil || len(bobList) != 0 {
		t.Fatalf("expected 0 bridges visible to bob, got %v (err=%v)", bobList, err)
	}
	if _, err := mgr.Invoke(context.Background(), bobID, bridge.ID, CapabilityRequest{
		Operation: "fs.read", RootAlias: "docs", RelPath: "note.txt",
	}); !errors.Is(err, ErrBridgeNotFound) {
		t.Fatalf("expected ErrBridgeNotFound for cross-user Invoke, got %v", err)
	}
	if err := mgr.RevokeBridge(context.Background(), bobID, bridge.ID); !errors.Is(err, ErrBridgeNotFound) {
		t.Fatalf("expected ErrBridgeNotFound for cross-user RevokeBridge, got %v", err)
	}

	// Capability intersection: fs_write disabled on client -> rejected; cli_exec disabled on server -> rejected!
	if _, err := mgr.Invoke(context.Background(), aliceID, bridge.ID, CapabilityRequest{
		Operation: "fs.write", RootAlias: "docs", RelPath: "x.txt", Content: "1",
	}); !errors.Is(err, ErrCapabilityDisabled) {
		t.Fatalf("expected ErrCapabilityDisabled for fs.write (client off), got %v", err)
	}
	if _, err := mgr.Invoke(context.Background(), aliceID, bridge.ID, CapabilityRequest{
		Operation: "cli.exec", Command: "echo", CwdAlias: "docs",
	}); !errors.Is(err, ErrCapabilityDisabled) {
		t.Fatalf("expected ErrCapabilityDisabled for cli.exec (server off), got %v", err)
	}

	// Authorized operation succeeds over RFC 6455 WebSocket.
	resp, err := mgr.Invoke(context.Background(), aliceID, bridge.ID, CapabilityRequest{
		Operation: "fs.read", RootAlias: "docs", RelPath: "note.txt",
	})
	if err != nil || !resp.OK || !strings.Contains(stringMustJSON(resp.Output), "alice-local-note") {
		t.Fatalf("expected successful remote read over WS bridge, resp=%+v err=%v", resp, err)
	}

	// Live revocation immediately tears down the tunnel and prevents further use or reconnect.
	if err := mgr.RevokeBridge(context.Background(), aliceID, bridge.ID); err != nil {
		t.Fatalf("RevokeBridge failed: %v", err)
	}
	select {
	case runErr := <-agentDone:
		if runErr == nil {
			t.Fatal("expected revoked agent loop to exit with error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for revoked agent shutdown")
	}

	if _, err := mgr.Invoke(context.Background(), aliceID, bridge.ID, CapabilityRequest{
		Operation: "fs.read", RootAlias: "docs", RelPath: "note.txt",
	}); !errors.Is(err, ErrBridgeNotFound) && !errors.Is(err, ErrBridgeRevoked) {
		t.Fatalf("expected failure after revocation, got %v", err)
	}

	// Reconnect attempt with revoked token must fail handshake.
	reconnCtx, reconnCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer reconnCancel()
	if err := agent.Run(reconnCtx); err == nil {
		t.Fatal("expected revoked token reconnect to fail")
	}
}

func stringMustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
