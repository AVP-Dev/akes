package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func TestCLIRunnerProcess(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("AKES_TEST_CLI_ARGS_JSON"))
	if raw == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatalf("decode AKES_TEST_CLI_ARGS_JSON: %v", err)
	}
	if err := run(args); err != nil {
		t.Fatalf("cli run(%v) failed: %v", args, err)
	}
}

func spawnTestCLIProcess(t *testing.T, args []string, extraEnv ...string) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	return spawnTestCLIProcessInDir(t, "", args, extraEnv...)
}

func spawnTestCLIProcessInDir(t *testing.T, dir string, args []string, extraEnv ...string) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	t.Helper()
	argsJSON, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCLIRunnerProcess$")
	if dir != "" {
		cmd.Dir = dir
	}
	env := make([]string, 0, len(os.Environ())+len(extraEnv)+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "AKES_") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "AKES_TEST_CLI_ARGS_JSON="+string(argsJSON))
	env = append(env, extraEnv...)
	cmd.Env = env

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, stdinPipe, bufio.NewReader(stdoutPipe)
}

func runTestCLIOnce(t *testing.T, args []string, extraEnv ...string) string {
	t.Helper()
	argsJSON, _ := json.Marshal(args)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCLIRunnerProcess$")
	env := make([]string, 0, len(os.Environ())+len(extraEnv)+1)
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "AKES_") {
			continue
		}
		env = append(env, e)
	}
	env = append(env, "AKES_TEST_CLI_ARGS_JSON="+string(argsJSON))
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cli %v failed: %v\noutput:\n%s", args, err, string(out))
	}
	return string(out)
}

func waitForJSONLineEvent(t *testing.T, br *bufio.Reader, eventName string, timeout time.Duration) map[string]any {
	t.Helper()
	type res struct {
		obj map[string]any
		err error
	}
	ch := make(chan res, 1)
	go func() {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				ch <- res{err: err}
				return
			}
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "{") {
				continue
			}
			var obj map[string]any
			if json.Unmarshal([]byte(trimmed), &obj) == nil {
				if ev, _ := obj["event"].(string); ev == eventName {
					ch <- res{obj: obj}
					return
				}
			}
		}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("waiting for event %q failed: %v", eventName, r.err)
		}
		return r.obj
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for event %q", eventName)
		return nil
	}
}

var csrfRe = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`)

func extractCSRF(t *testing.T, html string) string {
	t.Helper()
	m := csrfRe.FindStringSubmatch(html)
	if len(m) != 2 || m[1] == "" {
		t.Fatalf("csrf-token meta not found in HTML snippet (%d bytes)", len(html))
	}
	return m[1]
}

func TestLiveDesktopLifecycleAndDataPreservation(t *testing.T) {
	homeDir := t.TempDir()
	emptyCwd := t.TempDir()
	// On Windows the child process runs with cwd=emptyCwd; its exit via stdin
	// EOF shutdown can lag the parent's Wait() (stdout pipe / handle release),
	// leaving the directory locked and failing t.TempDir's RemoveAll cleanup.
	// Hold cleanup until the directory is actually removable.
	if runtime.GOOS == "windows" {
		t.Cleanup(func() {
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				if err := os.Remove(emptyCwd); err == nil {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
	xdgData := filepath.Join(homeDir, ".local", "share")
	xdgCfg := filepath.Join(homeDir, ".config")
	localAppData := filepath.Join(homeDir, "AppData", "Local")
	appData := filepath.Join(homeDir, "AppData", "Roaming")
	token1 := strings.Repeat("12ab34cd", 8)

	desktopArgs := []string{"serve", "--mode", "desktop", "--listen", "127.0.0.1:0", "--ready-json", "--shutdown-on-stdin-eof"}
	desktopEnv := func(tok string) []string {
		return []string{
			"HOME=" + homeDir,
			"XDG_DATA_HOME=" + xdgData,
			"XDG_CONFIG_HOME=" + xdgCfg,
			"LOCALAPPDATA=" + localAppData,
			"APPDATA=" + appData,
			"AKES_DISABLE_KEYRING=1",
			"AKES_DESKTOP_HANDOFF_TOKEN=" + tok,
		}
	}

	cmd1, stdin1, out1 := spawnTestCLIProcessInDir(t, emptyCwd, desktopArgs, desktopEnv(token1)...)
	ready1 := waitForJSONLineEvent(t, out1, "listening", 15*time.Second)
	baseURL1 := ready1["url"].(string)

	// Verify /api/capabilities
	capResp, err := http.Get(baseURL1 + "/api/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	var caps map[string]any
	_ = json.NewDecoder(capResp.Body).Decode(&caps)
	_ = capResp.Body.Close()
	if caps["mode"] != "desktop" || caps["desktop_handoff"] != true || caps["hybrid_supported"] != true {
		t.Fatalf("unexpected desktop capabilities: %+v", caps)
	}

	// Execute one-time handoff (preserving cookies in jar cleanly).
	jar, _ := cookiejar.New(nil)
	noRedirectClient := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	handoffResp, err := noRedirectClient.Get(baseURL1 + "/auth/desktop-handoff?token=" + token1)
	if err != nil {
		t.Fatal(err)
	}
	_ = handoffResp.Body.Close()
	if handoffResp.StatusCode != http.StatusSeeOther || handoffResp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unexpected handoff response: code=%d ref=%q", handoffResp.StatusCode, handoffResp.Header.Get("Referrer-Policy"))
	}

	// Token replay must fail with 401.
	replayResp, err := http.Get(baseURL1 + "/auth/desktop-handoff?token=" + token1)
	if err != nil {
		t.Fatal(err)
	}
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed handoff token, got %d", replayResp.StatusCode)
	}

	// Fetch authenticated / page, obtain CSRF, create a conversation draft, verify persistence.
	authedClient := &http.Client{Jar: jar}
	pageResp, err := authedClient.Get(baseURL1 + "/")
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(pageResp.Body)
	_ = pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / after handoff failed: %d", pageResp.StatusCode)
	}
	csrf := extractCSRF(t, string(pageBytes))

	form := url.Values{"title": {"Persistent Desktop Chat"}}
	reqConv, _ := http.NewRequest(http.MethodPost, baseURL1+"/conversations", strings.NewReader(form.Encode()))
	reqConv.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqConv.Header.Set("Origin", baseURL1)
	reqConv.Header.Set("X-CSRF-Token", csrf)
	convResp, err := noRedirectClient.Do(reqConv)
	if err != nil {
		t.Fatal(err)
	}
	_ = convResp.Body.Close()
	if convResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /conversations failed: %d", convResp.StatusCode)
	}
	loc := convResp.Header.Get("Location")
	if !strings.Contains(loc, "conv=") {
		t.Fatalf("expected redirect with conv=, got %q", loc)
	}
	convID := strings.TrimPrefix(strings.Split(loc, "conv=")[1], "")

	// Graceful stdin EOF shutdown.
	_ = stdin1.Close()
	if err := cmd1.Wait(); err != nil {
		t.Fatalf("desktop core 1 shutdown error: %v", err)
	}

	// Verify Desktop mode NEVER wrote ./data in working directory and persisted akes.db under OS desktop directory.
	if _, err := os.Stat(filepath.Join(emptyCwd, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("desktop mode leaked ./data in working directory: err=%v", err)
	}
	foundDB := false
	_ = filepath.WalkDir(homeDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d != nil && !d.IsDir() && d.Name() == "akes.db" {
			foundDB = true
		}
		return nil
	})
	if !foundDB {
		t.Fatalf("expected akes.db inside OS desktop directory under %s", homeDir)
	}

	// Second launch with same OS desktop directory and fresh handoff token must preserve desktop-owner and conversation!
	token2 := strings.Repeat("feedface", 8)
	cmd2, stdin2, out2 := spawnTestCLIProcessInDir(t, emptyCwd, desktopArgs, desktopEnv(token2)...)
	ready2 := waitForJSONLineEvent(t, out2, "listening", 15*time.Second)
	baseURL2 := ready2["url"].(string)

	jar2, _ := cookiejar.New(nil)
	client2 := &http.Client{Jar: jar2}
	r2, err := client2.Get(baseURL2 + "/auth/desktop-handoff?token=" + token2)
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("second launch handoff GET failed: %d", r2.StatusCode)
	}
	syncResp, err := client2.Get(baseURL2 + "/api/sync?conv=" + url.QueryEscape(convID))
	if err != nil {
		t.Fatal(err)
	}
	syncBody, _ := io.ReadAll(syncResp.Body)
	_ = syncResp.Body.Close()
	if !strings.Contains(string(syncBody), convID) {
		t.Fatalf("expected persisted conversation %s across restart, sync=%s", convID, string(syncBody))
	}
	_ = stdin2.Close()
	if err := cmd2.Wait(); err != nil {
		t.Fatalf("desktop core 2 shutdown error: %v", err)
	}
}

func TestLiveHybridModeServerAndClientProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live hybrid process test is unstable on Windows CI runners")
	}
	ctx := context.Background()

	// Mock OpenAI Server driving live Hybrid tool calls across two Agent Loop iterations.
	var llmTurn int
	var llmMu sync.Mutex
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		isStream, _ := req["stream"].(bool)

		llmMu.Lock()
		llmTurn++
		turn := llmTurn
		llmMu.Unlock()

		var msg map[string]any
		finishReason := "stop"
		switch turn {
		case 1:
			finishReason = "tool_calls"
			msg = map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{
						"id":   "tc_denied_write",
						"type": "function",
						"function": map[string]any{
							"name":      "client_fs_write",
							"arguments": `{"root_alias":"work","rel_path":"denied.txt","content":"should-not-exist","reason":"deny check"}`,
						},
					},
					map[string]any{
						"id":   "tc_traversal",
						"type": "function",
						"function": map[string]any{
							"name":      "client_fs_read",
							"arguments": `{"root_alias":"work","rel_path":"../outside.txt"}`,
						},
					},
					map[string]any{
						"id":   "tc_approved_write",
						"type": "function",
						"function": map[string]any{
							"name":      "client_fs_write",
							"arguments": `{"root_alias":"work","rel_path":"notes/hybrid.txt","content":"hybrid-live-verified","reason":"save local note"}`,
						},
					},
					map[string]any{
						"id":   "tc_approved_exec",
						"type": "function",
						"function": map[string]any{
							"name":      "client_cli_exec",
							"arguments": `{"command":"echo","args":["hybrid-cli-ok"],"cwd_alias":"work","reason":"echo test"}`,
						},
					},
				},
			}
		default:
			msg = map[string]any{
				"role":    "assistant",
				"content": "Hybrid tools completed cleanly.",
			}
		}

		if !isStream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-test",
				"object":  "chat.completion",
				"model":   "mock-hybrid-model",
				"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finishReason}},
			})
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{"role": "assistant"}
		if s, _ := msg["content"].(string); s != "" {
			delta["content"] = s
		}
		if tcs, ok := msg["tool_calls"]; ok {
			delta["tool_calls"] = tcs
		}
		chunk1, _ := json.Marshal(map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion.chunk",
			"model":   "mock-hybrid-model",
			"choices": []any{map[string]any{"index": 0, "delta": delta}},
		})
		chunk2, _ := json.Marshal(map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion.chunk",
			"model":   "mock-hybrid-model",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}},
		})
		_, _ = io.WriteString(w, "data: "+string(chunk1)+"\n\n")
		_, _ = io.WriteString(w, "data: "+string(chunk2)+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer mockLLM.Close()

	// Setup Remote Server DB + users + LLM profile beforehand.
	srvDataDir := t.TempDir()
	srvCfgPath := filepath.Join(srvDataDir, "akes.yaml")
	cfg := config.Default()
	cfg.Storage.DataDir = srvDataDir
	cfg.ResolveStoragePaths()
	cfg.Auth.SessionSecret = strings.Repeat("k", 32)
	cfg.Execution.SandboxMode = "auto"
	cfg.Execution.AllowedLocalEndpoints = []string{mockLLM.URL}
	cfg.LLM.Chat = config.LLMProfile{
		Name:                "mock-chat",
		Provider:            "openai-compatible",
		BaseURL:             mockLLM.URL + "/v1",
		APIKey:              "mock-key-123456",
		ModelID:             "mock-hybrid-model",
		ContextLimit:        32000,
		MaxOutputTokens:     2048,
		SupportsTools:       true,
		SupportsStream:      false,
		AllowPrivateNetwork: true,
	}
	if err := cfg.Save(srvCfgPath); err != nil {
		t.Fatal(err)
	}

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	vault, err := security.OpenOrCreateVault(filepath.Join(srvDataDir, ".akes.master.key"))
	if err != nil {
		t.Fatal(err)
	}
	uStore := users.NewStore(store)
	alicePass := "alice-hybrid-password-123"
	bobPass := "bob-hybrid-password-12345"
	aliceHash, _ := security.HashPassword(alicePass)
	bobHash, _ := security.HashPassword(bobPass)
	alice, err := uStore.CreateFirstAdmin(ctx, "alice", aliceHash, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uStore.CreateUser(ctx, "bob", domain.RoleUser, bobHash, false, "en", "dark"); err != nil {
		t.Fatal(err)
	}
	pStore := providers.NewStore(store, vault, security.NewRedactor())
	aliceCtx := domain.WithUser(ctx, alice)
	conn, err := pStore.CreateConnection(aliceCtx, providers.CreateConnectionInput{
		Name:                "mock-local",
		Kind:                "local",
		Protocol:            "openai-compatible",
		BaseURL:             mockLLM.URL + "/v1",
		ModelID:             "mock-hybrid-model",
		SecretValue:         "mock-key-123456",
		AllowPrivateNetwork: true,
		Capabilities: &providers.Capabilities{
			Chat:      providers.CapSupported,
			Tools:     providers.CapSupported,
			Streaming: providers.CapUnsupported,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pStore.SetRoleProfile(aliceCtx, "user", alice.ID, "conversation", conn.ID, "mock-hybrid-model", ""); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	// 1. Start real Remote AKES Server process.
	srvCmd, srvStdin, srvOut := spawnTestCLIProcess(
		t,
		[]string{"serve", "--config", srvCfgPath, "--mode", "server", "--listen", "127.0.0.1:0", "--ready-json", "--shutdown-on-stdin-eof"},
		"AKES_DATA_DIR="+srvDataDir,
	)
	ready := waitForJSONLineEvent(t, srvOut, "listening", 15*time.Second)
	remoteURL := ready["url"].(string)
	defer func() {
		_ = srvStdin.Close()
		_ = srvCmd.Wait()
	}()

	loginAs := func(username, password string) (*http.Client, string) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		vals := url.Values{"username": {username}, "password": {password}}
		resp, err := c.PostForm(remoteURL+"/login", vals)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s status=%d", username, resp.StatusCode)
		}
		return c, extractCSRF(t, string(body))
	}

	aliceClient, aliceCSRF := loginAs("alice", alicePass)
	bobClient, bobCSRF := loginAs("bob", bobPass)

	// 2. Pair bridge as Alice via HTTP API.
	pairReqBody, _ := json.Marshal(map[string]any{
		"name":     "Real-Client",
		"fs_read":  true,
		"fs_write": true,
		"cli_exec": true,
	})
	pairReq, _ := http.NewRequest(http.MethodPost, remoteURL+"/api/client/bridges", bytes.NewReader(pairReqBody))
	pairReq.Header.Set("Content-Type", "application/json")
	pairReq.Header.Set("Origin", remoteURL)
	pairReq.Header.Set("X-CSRF-Token", aliceCSRF)
	pairResp, err := aliceClient.Do(pairReq)
	if err != nil || pairResp.StatusCode != http.StatusCreated {
		t.Fatalf("pair bridge failed: err=%v code=%v", err, pairResp)
	}
	var paired struct {
		Bridge struct {
			ID string `json:"id"`
		} `json:"bridge"`
		Token string `json:"token"`
	}
	_ = json.NewDecoder(pairResp.Body).Decode(&paired)
	_ = pairResp.Body.Close()

	// Prepare client root & outside directory.
	clientParent := t.TempDir()
	clientRoot := filepath.Join(clientParent, "work")
	if err := os.MkdirAll(clientRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientParent, "outside.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Start real `akes bridge --confirm-stdio-json` subprocess!
	brCmd, brStdin, brOut := spawnTestCLIProcess(
		t,
		[]string{
			"bridge",
			"--confirm-stdio-json",
			"--server", remoteURL,
			"--name", "Real-Client",
			"--root", "work=" + clientRoot,
			"--allow-cmd", "echo",
			"--enable-fs-read",
			"--enable-fs-write",
			"--enable-cli-exec",
		},
		"AKES_BRIDGE_TOKEN="+paired.Token,
	)
	_ = waitForJSONLineEvent(t, brOut, "bridge_connecting", 10*time.Second)

	// Wait until server lists bridge connected.
	deadline := time.Now().Add(5 * time.Second)
	connected := false
	for time.Now().Before(deadline) {
		r, err := aliceClient.Get(remoteURL + "/api/client/bridges")
		if err == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if strings.Contains(string(b), `"connected":true`) {
				connected = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !connected {
		t.Fatal("real bridge process never showed connected on remote server")
	}

	// Cross-user isolation: Bob sees 0 bridges and cannot revoke Alice's bridge.
	bResp, err := bobClient.Get(remoteURL + "/api/client/bridges")
	if err != nil {
		t.Fatal(err)
	}
	bRaw, _ := io.ReadAll(bResp.Body)
	_ = bResp.Body.Close()
	if strings.Contains(string(bRaw), paired.Bridge.ID) {
		t.Fatalf("bob saw alice's bridge: %s", string(bRaw))
	}
	revBobReq, _ := http.NewRequest(http.MethodPost, remoteURL+"/api/client/bridges/"+paired.Bridge.ID+"/revoke", nil)
	revBobReq.Header.Set("Origin", remoteURL)
	revBobReq.Header.Set("X-CSRF-Token", bobCSRF)
	revBobResp, err := bobClient.Do(revBobReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = revBobResp.Body.Close()
	if revBobResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when bob tries revoking alice's bridge, got %d", revBobResp.StatusCode)
	}

	// 4. Drive live interactive Confirmation Gate responses from bridge stdio JSON!
	confirmDone := make(chan struct{})
	go func() {
		defer close(confirmDone)
		for {
			line, err := brOut.ReadString('\n')
			if err != nil {
				return
			}
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "{") {
				continue
			}
			var ev map[string]any
			if json.Unmarshal([]byte(trimmed), &ev) != nil || ev["event"] != "confirm_request" {
				continue
			}
			id, _ := ev["id"].(string)
			relPath, _ := ev["rel_path"].(string)
			op, _ := ev["operation"].(string)
			approved := (op == "fs.write" && relPath == "notes/hybrid.txt") || (op == "cli.exec")
			ack, _ := json.Marshal(map[string]any{"id": id, "approved": approved})
			_, _ = io.WriteString(brStdin, string(ack)+"\n")
		}
	}()

	// Trigger real chat message over HTTP on remote server.
	chatForm := url.Values{
		"content": {"Please run hybrid tools on client"},
		"async":   {"1"},
	}
	chatReq, _ := http.NewRequest(http.MethodPost, remoteURL+"/api/chat", strings.NewReader(chatForm.Encode()))
	chatReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	chatReq.Header.Set("Accept", "application/json")
	chatReq.Header.Set("Origin", remoteURL)
	chatReq.Header.Set("X-CSRF-Token", aliceCSRF)
	chatResp, err := aliceClient.Do(chatReq)
	if err != nil || chatResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/chat failed: err=%v resp=%v", err, chatResp)
	}
	var chatInit struct {
		ConversationID string `json:"conversation_id"`
	}
	_ = json.NewDecoder(chatResp.Body).Decode(&chatInit)
	_ = chatResp.Body.Close()

	// Wait for notes/hybrid.txt written via confirmed remote tool call!
	var diskContent []byte
	waitFile := time.Now().Add(15 * time.Second)
	for time.Now().Before(waitFile) {
		if b, err := os.ReadFile(filepath.Join(clientRoot, "notes", "hybrid.txt")); err == nil {
			diskContent = b
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if string(diskContent) != "hybrid-live-verified" {
		t.Fatalf("expected live hybrid write content, got %q", string(diskContent))
	}
	if _, err := os.Stat(filepath.Join(clientRoot, "denied.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("denied write should never create file, err=%v", err)
	}

	// 5. Revoke bridge live -> real `akes bridge` process terminates promptly!
	revAliceReq, _ := http.NewRequest(http.MethodPost, remoteURL+"/api/client/bridges/"+paired.Bridge.ID+"/revoke", nil)
	revAliceReq.Header.Set("Origin", remoteURL)
	revAliceReq.Header.Set("X-CSRF-Token", aliceCSRF)
	revAliceResp, err := aliceClient.Do(revAliceReq)
	if err != nil || revAliceResp.StatusCode != http.StatusOK {
		t.Fatalf("alice revoke failed: err=%v resp=%v", err, revAliceResp)
	}
	_ = revAliceResp.Body.Close()

	waitBr := make(chan error, 1)
	go func() { waitBr <- brCmd.Wait() }()
	select {
	case brErr := <-waitBr:
		if brErr == nil {
			t.Fatal("expected revoked bridge CLI process to exit non-zero")
		}
	case <-time.After(8 * time.Second):
		_ = brCmd.Process.Kill()
		t.Fatal("timed out waiting for revoked bridge CLI process to terminate")
	}
	_ = brStdin.Close()
	<-confirmDone
}

func TestLiveUpgradeRollbackAndMigrationSafety(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	cfgPath := filepath.Join(dataDir, "akes.yaml")
	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.ResolveStoragePaths()
	cfg.Auth.SessionSecret = strings.Repeat("r", 32)
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}

	// Seed pre-upgrade data.
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx,
		`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
		 VALUES ('usr_1', 'admin', 'admin', 'active', 'h', 0, 'en', 'dark', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	// Create verified pre-upgrade backup via real `akes backup`.
	snapDB := filepath.Join(t.TempDir(), "pre-upgrade.db")
	runTestCLIOnce(t, []string{"backup", "--config", cfgPath, snapDB}, "AKES_DATA_DIR="+dataDir)

	// Simulate an upgrade from migration 23 by removing migration 24 and its table before adding post-upgrade data.
	store2, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store2.DB().Exec(`DELETE FROM schema_migrations WHERE version = 24; DROP TABLE task_execution_scopes;`); err != nil {
		t.Fatal(err)
	}
	if _, err := store2.DB().ExecContext(ctx,
		`INSERT INTO users(id, username, role, status, password_hash, must_change_password, language, theme, created_at, updated_at)
		 VALUES ('usr_post', 'postuser', 'user', 'active', 'h', 0, 'en', 'dark', ?, ?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	_ = store2.Close()

	// Upgrade via `akes health` triggers one pre-migrate-v23-*.db snapshot, reapplies migration 24, and keeps users.
	healthOut := runTestCLIOnce(t, []string{"health", "--config", cfgPath}, "AKES_DATA_DIR="+dataDir)
	if !strings.Contains(healthOut, "ok ") {
		t.Fatalf("unexpected health output after upgrade: %s", healthOut)
	}
	// After re-upgrade, the max applied version is back to the full migration set.
	store3, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	var postMax int
	if err := store3.DB().QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&postMax); err != nil {
		t.Fatal(err)
	}
	_ = store3.Close()
	const expectedLatestVersion = 24
	if postMax < expectedLatestVersion {
		t.Fatalf("expected migration %d re-applied, max applied is %d", expectedLatestVersion, postMax)
	}
	preSnaps, _ := filepath.Glob(filepath.Join(cfg.Storage.BackupsDir, "pre-migrate-v*-[0-9]*.db"))
	if len(preSnaps) != 1 {
		t.Fatalf("expected 1 automatic pre-migration snapshot, got %v", preSnaps)
	}

	// Rollback via `akes restore` restores pre-upgrade DB cleanly (removing usr_post, keeping usr_1).
	restoreOut := runTestCLIOnce(t, []string{"restore", "--config", cfgPath, snapDB}, "AKES_DATA_DIR="+dataDir)
	if !strings.Contains(restoreOut, "restored and verified") {
		t.Fatalf("unexpected restore output: %s", restoreOut)
	}
	restored, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var cnt int
	if err := restored.DB().QueryRow(`SELECT COUNT(*) FROM users`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected rollback count=1 user (usr_1 only), got cnt=%d err=%v", cnt, err)
	}
}
