package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/app"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
)

func TestFullAppVerticalSliceE2E(t *testing.T) {
	dataDir := t.TempDir()
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "auth.go"), []byte("package auth\n// bug here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "auth.go")
	runGit("commit", "-m", "initial")

	// Mock OpenAI-compatible LLM & ASR server
	mockAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			var reqBody struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if len(reqBody.Messages) >= 2 && strings.Contains(reqBody.Messages[0].Content, "AKES Critic") {
				var taskID, specHash, revID string
				for _, line := range strings.Split(reqBody.Messages[1].Content, "\n") {
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "- task_id: ") {
						taskID = strings.TrimPrefix(line, "- task_id: ")
					} else if strings.HasPrefix(line, "- spec_hash: ") {
						specHash = strings.TrimPrefix(line, "- spec_hash: ")
					} else if strings.HasPrefix(line, "- revision_id: ") {
						revID = strings.TrimPrefix(line, "- revision_id: ")
					}
				}
				revJSON, _ := json.Marshal(map[string]any{
					"schema_version": 1,
					"task_id":        taskID,
					"spec_hash":      specHash,
					"revision_id":    revID,
					"decision":       "approve",
					"criteria":       []any{},
					"findings":       []any{},
					"summary":        "E2E verified",
				})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"model": "mock-llm",
					"choices": []map[string]any{{
						"message":       map[string]any{"content": string(revJSON)},
						"finish_reason": "stop",
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "mock-llm",
				"choices": []map[string]any{{
					"message":       map[string]any{"content": "Found issue in auth.go:2"},
					"finish_reason": "stop",
				}},
			})
		case "/v1/audio/transcriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "Check auth.go",
				"language": "en",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockAI.Close()

	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.ResolveStoragePaths()
	sessSecret, _ := security.GenerateRandomToken(24)
	cfg.Auth.SessionSecret = sessSecret
	cfg.LLM.Chat.BaseURL = mockAI.URL + "/v1"
	cfg.LLM.Chat.APIKey = "mock-llm-key"
	cfg.LLM.Chat.SupportsStream = false
	cfg.LLM.Chat.SupportsVision = true
	cfg.LLM.Chat.AllowPrivateNetwork = true
	cfg.ASR.Enabled = true
	cfg.ASR.BaseURL = mockAI.URL + "/v1"
	cfg.ASR.APIKey = "mock-asr-key"
	cfg.ASR.AllowPrivateNetwork = true
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}
	if security.DetectSandbox("auto") == "" {
		cfg.Execution.SandboxMode = "none"
		cfg.Execution.AllowUnisolated = true
	}

	application, err := app.New(cfg, filepath.Join(dataDir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer application.Close()
	defer cancel()
	if err := application.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Register deterministic mock agent
	application.Agents.Register(agents.GenericAdapter{
		AgentName: "mock-fix",
		Binary:    "sh",
		ArgTmpl:   []string{"-c", "echo 'package auth\n// fixed' > auth.go"},
	})

	ts := httptest.NewServer(application.Web.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	cli := &http.Client{
		Jar: jar,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Setup password via /setup (requires local bootstrap token)
	bootTokBytes, err := os.ReadFile(filepath.Join(dataDir, ".akes.bootstrap.token"))
	if err != nil {
		t.Fatalf("read bootstrap token: %v", err)
	}
	pass := strings.Join([]string{"akes", "e2e", "pass", "99", "long"}, "-")
	setupForm := url.Values{
		"bootstrap_token":  {strings.TrimSpace(string(bootTokBytes))},
		"username":         {"admin"},
		"password":         {pass},
		"password_confirm": {pass},
	}
	resp, err := cli.PostForm(ts.URL+"/setup", setupForm)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	adminUser, err := application.Users.GetByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("failed to load admin user: %v", err)
	}
	ctx = domain.WithUser(ctx, adminUser)

	// Configure admin's personal Chat/Critic/ASR provider connections (no global fallback)
	chatConn, err := application.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name:                "MockE2EChat",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             mockAI.URL + "/v1",
		ModelID:             "mock-llm",
		SecretValue:         "mock-llm-key",
		AllowPrivateNetwork: true,
		Capabilities: &providers.Capabilities{
			Chat:      providers.CapSupported,
			Streaming: providers.CapUnsupported,
			Tools:     providers.CapSupported,
			Vision:    providers.CapSupported,
		},
	})
	if err != nil {
		t.Fatalf("create chat provider: %v", err)
	}
	_ = application.Providers.SetRoleProfile(ctx, "user", "", "conversation", chatConn.ID, "mock-llm", "")
	asrConn, err := application.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name:                "MockE2EASR",
		Kind:                "local",
		ProviderPreset:      "custom_local",
		BaseURL:             mockAI.URL + "/v1",
		ModelID:             "whisper-1",
		SecretValue:         "mock-asr-key",
		AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatalf("create asr provider: %v", err)
	}
	_ = application.Providers.SetRoleProfile(ctx, "user", "", "asr", asrConn.ID, "whisper-1", "")

	// 2. Fetch / and extract CSRF token
	resp, err = cli.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: resp=%v err=%v", resp, err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	m := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindSubmatch(htmlBytes)
	if len(m) != 2 {
		t.Fatal("missing csrf token in home page")
	}
	csrf := string(m[1])

	// 3. Register local project (confined to repositories/<user_id>/)
	userRepoDir := filepath.Join(cfg.Storage.RepositoriesDir, adminUser.ID, "demoauth")
	if err := os.MkdirAll(filepath.Dir(userRepoDir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repoDir, userRepoDir); err != nil {
		t.Fatal(err)
	}
	projForm := url.Values{
		"csrf_token": {csrf},
		"name":       {"DemoAuth"},
		"local_path": {userRepoDir},
	}
	resp, err = cli.PostForm(ts.URL+"/projects", projForm)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create project failed: %v", err)
	}
	_ = resp.Body.Close()

	projs, err := application.Projects.List(ctx, "DemoAuth")
	if err != nil || len(projs) != 1 {
		t.Fatalf("expected registered project, got %+v err=%v", projs, err)
	}

	// 4. Test voice ASR transcription endpoint
	var asrBuf bytes.Buffer
	mw := multipart.NewWriter(&asrBuf)
	fw, _ := mw.CreateFormFile("audio", "voice.webm")
	_, _ = fw.Write([]byte("fake-audio"))
	_ = mw.Close()
	asrReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/speech/transcribe", &asrBuf)
	asrReq.Header.Set("Content-Type", mw.FormDataContentType())
	asrReq.Header.Set("X-CSRF-Token", csrf)
	resp, err = cli.Do(asrReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("transcribe failed: resp=%v err=%v", resp, err)
	}
	var tr struct{ Text string }
	_ = json.NewDecoder(resp.Body).Decode(&tr)
	_ = resp.Body.Close()
	if tr.Text != "Check auth.go" {
		t.Fatalf("unexpected ASR transcript: %+v", tr)
	}

	// 5. Create conversation and run Agent Loop turn
	conv, err := application.Conversation.CreateConversation(ctx, projs[0].ID, "Auth bug", "en")
	if err != nil {
		t.Fatal(err)
	}
	msgForm := url.Values{
		"csrf_token": {csrf},
		"content":    {"Check auth.go"},
	}
	resp, err = cli.PostForm(ts.URL+"/api/conversations/"+conv.ID+"/messages", msgForm)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("post message failed: %v", err)
	}
	_ = resp.Body.Close()

	msgs, _ := application.Conversation.ListMessages(ctx, conv.ID, 20)
	if len(msgs) < 2 || !strings.Contains(msgs[len(msgs)-1].Content, "auth.go") {
		t.Fatalf("unexpected conversation messages: %+v", msgs)
	}

	// 6. Create task, approve via HTTP, wait for completion, check diff & backup
	allowUniso := ""
	cfg.Execution.AllowedLocalEndpoints = []string{"*"}
	if security.DetectSandbox("auto") == "" {
		allowUniso = "1"
	}
	taskForm := url.Values{
		"csrf_token":     {csrf},
		"project_id":     {projs[0].ID},
		"title":          {"Fix auth.go"},
		"description":    {"Fix bug in auth.go"},
		"assigned_agent": {"mock-fix"},
	}
	resp, err = cli.PostForm(ts.URL+"/tasks", taskForm)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create task failed: %v", err)
	}
	_ = resp.Body.Close()

	tList, _ := application.Tasks.List(ctx, projs[0].ID, "", 5)
	if len(tList) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tList))
	}
	aprForm := url.Values{
		"csrf_token":       {csrf},
		"allow_unisolated": {allowUniso},
	}
	resp, err = cli.PostForm(ts.URL+"/tasks/"+tList[0].ID+"/approve", aprForm)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve task failed: %v", err)
	}
	_ = resp.Body.Close()

	deadline := time.Now().Add(15 * time.Second)
	var finalStatus domain.TaskStatus
	for time.Now().Before(deadline) {
		tk, _ := application.Tasks.Get(ctx, tList[0].ID)
		finalStatus = tk.Status
		if finalStatus == domain.TaskCompleted || finalStatus == domain.TaskFailed || finalStatus == domain.TaskBlocked {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if finalStatus != domain.TaskCompleted {
		tk, _ := application.Tasks.Get(ctx, tList[0].ID)
		ex, _ := application.Tasks.ListExecutions(ctx, tList[0].ID)
		t.Fatalf("expected task completed, got %s (summary=%q execs=%+v)", finalStatus, tk.Summary, ex)
	}

	// Verify /tasks/{id}/diff returns actual git diff
	resp, err = cli.Get(ts.URL + "/tasks/" + tList[0].ID + "/diff")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get diff failed: %v", err)
	}
	diffBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(diffBytes), "// fixed") {
		t.Fatalf("expected diff to contain // fixed, got %q", string(diffBytes))
	}

	// Verify /tasks/{id}/review returns persisted Critic approval JSON
	resp, err = cli.Get(ts.URL + "/tasks/" + tList[0].ID + "/review")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get review failed: %v", err)
	}
	revBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(revBytes), `"approve"`) {
		t.Fatalf("expected persisted approve review JSON, got %q", string(revBytes))
	}

	// Verify PWA manifest and service worker are served cleanly
	for _, p := range []string{"/manifest.webmanifest", "/sw.js"} {
		r, err := cli.Get(ts.URL + p)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %v err=%v", p, r, err)
		}
		_ = r.Body.Close()
	}

	// Verify LLM profile is accessible without compile errors
	_ = llm.ChatRequest{}
	cancel()
}
