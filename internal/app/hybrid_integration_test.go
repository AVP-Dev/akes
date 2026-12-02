package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/hybrid"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestHybridModeHTTPAPIAndToolRegistryEndToEnd(t *testing.T) {
	app := newTestApp(t)
	handler := app.Web.Handler()

	// Create admin user (alice) and regular user (bob).
	aliceHash, _ := security.HashPassword("alice-strong-pass-99")
	alice, err := app.Users.CreateFirstAdmin(context.Background(), "alice", aliceHash, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	bobHash, _ := security.HashPassword("bob-strong-pass-99")
	bob, err := app.Users.CreateUser(context.Background(), "bob", domain.RoleUser, bobHash, false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}

	aliceSess, err := app.Web.Sessions().Create(context.Background(), alice.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	bobSess, err := app.Web.Sessions().Create(context.Background(), bob.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(handler)
	defer srv.Close()

	// Pair a bridge for Alice via authenticated POST /api/client/bridges.
	pairBody, _ := json.Marshal(map[string]any{
		"name":     "Alice Desktop",
		"fs_read":  true,
		"fs_write": true,
		"cli_exec": false,
	})
	pairReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/client/bridges", bytes.NewReader(pairBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("Origin", srv.URL)
	pairReq.Header.Set("X-CSRF-Token", aliceSess.CSRFToken)
	pairReq.AddCookie(&http.Cookie{Name: "akes_session", Value: aliceSess.Token})
	pairResp, err := http.DefaultClient.Do(pairReq)
	if err != nil {
		t.Fatal(err)
	}
	defer pairResp.Body.Close()
	if pairResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", pairResp.StatusCode)
	}
	var paired struct {
		Bridge hybrid.ClientBridge `json:"bridge"`
		Token  string              `json:"token"`
	}
	if err := json.NewDecoder(pairResp.Body).Decode(&paired); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(paired.Token, hybrid.TokenPrefix) {
		t.Fatalf("unexpected bridge token: %q", paired.Token)
	}

	// Bob cannot list or revoke Alice's bridge over HTTP API.
	bobListReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/client/bridges", nil)
	bobListReq.AddCookie(&http.Cookie{Name: "akes_session", Value: bobSess.Token})
	bobListResp, err := http.DefaultClient.Do(bobListReq)
	if err != nil {
		t.Fatal(err)
	}
	defer bobListResp.Body.Close()
	var bobList struct {
		Bridges []hybrid.ClientBridge `json:"bridges"`
	}
	_ = json.NewDecoder(bobListResp.Body).Decode(&bobList)
	if len(bobList.Bridges) != 0 {
		t.Fatalf("cross-user HTTP leak: bob saw bridges %+v", bobList.Bridges)
	}

	bobRevokeReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/client/bridges/"+paired.Bridge.ID+"/revoke", nil)
	bobRevokeReq.Header.Set("Origin", srv.URL)
	bobRevokeReq.Header.Set("X-CSRF-Token", bobSess.CSRFToken)
	bobRevokeReq.AddCookie(&http.Cookie{Name: "akes_session", Value: bobSess.Token})
	bobRevokeResp, err := http.DefaultClient.Do(bobRevokeReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = bobRevokeResp.Body.Close()
	if bobRevokeResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when bob tries to revoke alice's bridge, got %d", bobRevokeResp.StatusCode)
	}

	// Connect Alice's BridgeAgent over live httptest WebSocket.
	localRoot := t.TempDir()
	agent, err := hybrid.NewBridgeAgent(hybrid.AgentConfig{
		ServerURL:    srv.URL,
		BridgeToken:  paired.Token,
		ClientName:   "Alice-Workstation",
		Capabilities: hybrid.CapabilitySet{FSRead: true, FSWrite: true},
		Roots:        map[string]string{"proj": localRoot},
		ConfirmFunc: func(ctx context.Context, req hybrid.CapabilityRequest) (bool, error) {
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = agent.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := app.Hybrid.ListBridges(context.Background(), alice.ID)
		if len(list) == 1 && list[0].Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Execute client.fs.write & client.fs.read through app.Registry authenticated as Alice!
	aliceCtx := domain.WithUser(context.Background(), alice)
	writeRes := app.Registry.Execute(aliceCtx, "client.fs.write", `{"root_alias":"proj","rel_path":"hello.md","content":"hybrid e2e ok","reason":"verify integration"}`)
	if !writeRes.OK {
		t.Fatalf("client.fs.write via Registry failed: %+v", writeRes)
	}
	diskData, err := os.ReadFile(filepath.Join(localRoot, "hello.md"))
	if err != nil || string(diskData) != "hybrid e2e ok" {
		t.Fatalf("expected file written locally inside root, data=%q err=%v", string(diskData), err)
	}
	readRes := app.Registry.Execute(aliceCtx, "client.fs.read", `{"root_alias":"proj","rel_path":"hello.md"}`)
	if !readRes.OK || !strings.Contains(readRes.Output, "hybrid e2e ok") {
		t.Fatalf("client.fs.read via Registry failed: %+v", readRes)
	}

	// Bob executing client.fs.read via Registry cannot access Alice's active bridge!
	bobCtx := domain.WithUser(context.Background(), bob)
	bobToolRes := app.Registry.Execute(bobCtx, "client.fs.read", `{"root_alias":"proj","rel_path":"hello.md"}`)
	if bobToolRes.OK {
		t.Fatalf("cross-user Registry tool call succeeded unexpectedly: %+v", bobToolRes)
	}
}
