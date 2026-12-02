package execruntime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

type testEnv struct {
	cfg      *config.Config
	store    *storage.Store
	projSvc  *projects.Service
	attStore *attachments.Store
	svc      *Service
	reg      *tools.Registry
	ctxU1    context.Context
	ctxU2    context.Context
	convU1   string
	projU1   string
}

func newTestEnv(t *testing.T, mutCfg func(*config.Config)) *testEnv {
	t.Helper()
	dir := t.TempDir()
	// Resolve canonical temp path (handles macOS /var -> /private/var symlink cleanly).
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}
	if mutCfg != nil {
		mutCfg(cfg)
	}
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Seed two users and one conversation/project for u1.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, uid := range []string{"u1", "u2"} {
		_, err := store.DB().Exec(`INSERT INTO users(id, username, role, status, password_hash, created_at, updated_at) VALUES (?, ?, 'user', 'active', 'hash', ?, ?)`,
			uid, "user_"+uid, now, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	convID := "conv_u1_1"
	if _, err := store.DB().Exec(`INSERT INTO conversations(id, user_id, title, language, created_at, updated_at) VALUES (?, 'u1', 'Test Conv', 'en', ?, ?)`,
		convID, now, now); err != nil {
		t.Fatal(err)
	}

	gitCli := git.NewClient()
	ghCli := github.NewClient(cfg.GitHub, security.NewRedactor())
	projSvc := projects.NewService(store, gitCli, ghCli, cfg.Storage.RepositoriesDir)
	projSvc.SetRestrictLocalPath(true)

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleUser})
	ctxU1 = domain.WithConversationID(ctxU1, convID)
	ctxU2 := domain.WithUser(context.Background(), &domain.User{ID: "u2", Role: domain.RoleUser})

	proj, err := projSvc.Register(ctxU1, projects.RegisterInput{
		Name:         "demo-proj",
		InitLocalDir: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	attStore := attachments.NewStore(store, cfg.Storage.AttachmentsDir, cfg.Storage.MaxAttachmentBytes)
	redactor := security.NewRedactor("SUPER_SECRET_KEY_123456")

	svc, err := NewService(ServiceDeps{
		Config:      cfg,
		ConfigPath:  filepath.Join(dir, "akes.yaml"),
		Store:       store,
		Projects:    projSvc,
		Attachments: attStore,
		Redactor:    redactor,
	})
	if err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry(cfg.Storage.MaxToolOutputBytes, nil, redactor, store)
	if err := RegisterTools(reg, svc); err != nil {
		t.Fatal(err)
	}

	return &testEnv{
		cfg:      cfg,
		store:    store,
		projSvc:  projSvc,
		attStore: attStore,
		svc:      svc,
		reg:      reg,
		ctxU1:    ctxU1,
		ctxU2:    ctxU2,
		convU1:   convID,
		projU1:   proj.ID,
	}
}

func requireSandboxVerified(t *testing.T, svc *Service) CapabilityReport {
	t.Helper()
	caps := svc.ProbeCapabilities(context.Background())
	if !caps.ExecutionAvailable || !caps.SandboxVerified {
		t.Skipf("verified OS/container sandbox unavailable on this host: backend=%s err=%s", caps.SandboxBackend, caps.SandboxError)
	}
	return caps
}

func TestWorkspaceCreationOwnershipAndPersistence(t *testing.T) {
	env := newTestEnv(t, nil)

	// Invalid type rejected.
	if _, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceType("invalid"), "", ""); !errors.Is(err, ErrInvalidWorkspaceType) {
		t.Fatalf("expected ErrInvalidWorkspaceType, got %v", err)
	}

	// Temporary workspace is fresh each time and placed under temporary/.
	t1, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	t2, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	if t1.ID == t2.ID {
		t.Fatal("expected distinct IDs for temporary workspaces")
	}
	if !strings.Contains(t1.RootPath, filepath.Join("workspaces", "temporary")) {
		t.Fatalf("unexpected temporary root: %s", t1.RootPath)
	}

	// Conversation workspace persists and is reused across turns.
	c1, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.WriteFile(env.ctxU1, c1.ID, "state.txt", "hello-turn-1", "utf-8"); err != nil {
		t.Fatal(err)
	}
	c2, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	if c1.ID != c2.ID {
		t.Fatalf("expected conversation workspace reuse: %s != %s", c1.ID, c2.ID)
	}
	rd, err := env.svc.ReadFile(env.ctxU1, c2.ID, "state.txt", 1, 10)
	if err != nil || rd.Content != "hello-turn-1" {
		t.Fatalf("expected persisted file across conversation turns, got %+v err=%v", rd, err)
	}

	// Project workspace requires valid owned project_id and persists under projects/.
	if _, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceProject, "", ""); err == nil {
		t.Fatal("expected missing project_id to fail")
	}
	if _, err := env.svc.CreateWorkspace(env.ctxU2, WorkspaceProject, "", env.projU1); err == nil {
		t.Fatal("expected cross-user project workspace creation to fail")
	}
	p1, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceProject, "", env.projU1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p1.RootPath, filepath.Join("workspaces", "projects")) {
		t.Fatalf("unexpected project workspace root: %s", p1.RootPath)
	}

	// Ownership isolation: u2 cannot read, write, list, execute, or delete u1 workspace.
	if _, err := env.svc.ReadFile(env.ctxU2, c1.ID, "state.txt", 1, 10); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound for cross-user read, got %v", err)
	}
	if _, err := env.svc.WriteFile(env.ctxU2, c1.ID, "pwn.txt", "x", "utf-8"); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound for cross-user write, got %v", err)
	}
	if _, err := env.svc.ListFiles(env.ctxU2, c1.ID, "", false); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound for cross-user list, got %v", err)
	}
	if err := env.svc.DeleteWorkspace(env.ctxU2, t1.ID, false); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("expected ErrWorkspaceNotFound for cross-user delete, got %v", err)
	}
}

func TestFileReadWritePaginationTraversalAndSymlinks(t *testing.T) {
	env := newTestEnv(t, nil)
	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// UTF-8 write & paginated read.
	var lines []string
	for i := 1; i <= 10; i++ {
		lines = append(lines, "line-"+string(rune('0'+i%10)))
	}
	if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, "sub/data.txt", strings.Join(lines, "\n"), "utf-8"); err != nil {
		t.Fatal(err)
	}
	rd, err := env.svc.ReadFile(env.ctxU1, ws.ID, "sub/data.txt", 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if rd.StartLine != 3 || rd.EndLine != 6 || rd.TotalLines != 10 || !rd.Truncated || len(strings.Split(rd.Content, "\n")) != 4 {
		t.Fatalf("unexpected paginated read result: %+v", rd)
	}

	// Base64 write.
	rawBytes := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, "bin/test.bin", base64.StdEncoding.EncodeToString(rawBytes), "base64"); err != nil {
		t.Fatal(err)
	}
	gotBytes, err := os.ReadFile(filepath.Join(ws.RootPath, "bin", "test.bin"))
	if err != nil || !bytes.Equal(gotBytes, rawBytes) {
		t.Fatalf("base64 write mismatch: got=%v err=%v", gotBytes, err)
	}

	// Path traversal & sensitive path rejections.
	for _, bad := range []string{"../escape.txt", "/etc/passwd", "sub/../../escape.txt", ".env", ".git/config", "akes.yaml"} {
		if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, bad, "x", "utf-8"); err == nil {
			t.Fatalf("expected WriteFile(%q) to fail", bad)
		}
		if _, err := env.svc.ReadFile(env.ctxU1, ws.ID, bad, 1, 10); err == nil {
			t.Fatalf("expected ReadFile(%q) to fail", bad)
		}
	}

	// Symlink escape prevention for read, write, list.
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(ws.RootPath, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(ws.RootPath, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.ReadFile(env.ctxU1, ws.ID, "link.txt", 1, 10); err == nil {
		t.Fatal("expected symlink file read to fail")
	}
	if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, "link.txt", "overwrite", "utf-8"); err == nil {
		t.Fatal("expected symlink file write to fail")
	}
	if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, "linkdir/new.txt", "escape", "utf-8"); err == nil {
		t.Fatal("expected write through symlinked dir to fail")
	}
	entries, err := env.svc.ListFiles(env.ctxU1, ws.ID, "", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Path, "link") || strings.Contains(e.Path, "secret.txt") {
			t.Fatalf("symlink escaped into listing: %+v", e)
		}
	}
}

func TestWorkspaceCleanupProtectsConversationAndProject(t *testing.T) {
	env := newTestEnv(t, nil)

	tmpWS, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}
	convWS, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	projWS, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceProject, "", env.projU1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.WriteFile(env.ctxU1, convWS.ID, "keep.txt", "conv", "utf-8"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.WriteFile(env.ctxU1, projWS.ID, "keep.txt", "proj", "utf-8"); err != nil {
		t.Fatal(err)
	}

	// Backdate temporary workspace expiry to trigger cleanup.
	past := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339Nano)
	if _, err := env.store.DB().Exec(`UPDATE exec_workspaces SET expires_at = ? WHERE id = ?`, past, tmpWS.ID); err != nil {
		t.Fatal(err)
	}
	cleaned, err := env.svc.CleanupExpired(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cleaned != 1 {
		t.Fatalf("expected 1 expired workspace cleaned, got %d", cleaned)
	}
	if _, err := os.Stat(tmpWS.RootPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired temp directory to be removed, err=%v", err)
	}
	if _, err := env.svc.GetWorkspace(env.ctxU1, tmpWS.ID); !errors.Is(err, ErrWorkspaceInactive) {
		t.Fatalf("expected ErrWorkspaceInactive after expiration, got %v", err)
	}

	// Even if someone forcibly sets expires_at on project workspace, CleanupExpired must NEVER remove it.
	_, _ = env.store.DB().Exec(`UPDATE exec_workspaces SET expires_at = ? WHERE id = ?`, past, projWS.ID)
	cleaned2, err := env.svc.CleanupExpired(context.Background())
	if err != nil || cleaned2 != 0 {
		t.Fatalf("unexpected cleanup on project workspace: cleaned=%d err=%v", cleaned2, err)
	}
	if _, err := env.svc.ReadFile(env.ctxU1, convWS.ID, "keep.txt", 1, 10); err != nil {
		t.Fatalf("conversation workspace was unexpectedly removed: %v", err)
	}
	if _, err := env.svc.ReadFile(env.ctxU1, projWS.ID, "keep.txt", 1, 10); err != nil {
		t.Fatalf("project workspace was unexpectedly removed: %v", err)
	}
	if err := env.svc.DeleteWorkspace(env.ctxU1, projWS.ID, false); err == nil {
		t.Fatal("expected DeleteWorkspace(allowProject=false) to refuse deleting project workspace")
	}
}

func TestCodeExecutePythonGoBashAndArtifacts(t *testing.T) {
	env := newTestEnv(t, nil)
	caps := requireSandboxVerified(t, env.svc)

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Python execution + artifact generation + arguments.
	if caps.Languages[LangPython].Available {
		res, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
			WorkspaceID: ws.ID,
			Language:    LangPython,
			Code: `import sys, json
with open("result.json", "w") as f:
    json.dump({"args": sys.argv[1:], "sum": 2 + 3}, f)
print("py-ok:" + ",".join(sys.argv[1:]))
`,
			Arguments: []string{"alpha", "beta"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != ExecCompleted || res.ExitCode != 0 || !strings.Contains(res.Stdout, "py-ok:alpha,beta") {
			t.Fatalf("unexpected python execution result: %+v", res)
		}
		if len(res.GeneratedArtifacts) != 1 || res.GeneratedArtifacts[0].Filename != "result.json" {
			t.Fatalf("expected result.json artifact, got %+v", res.GeneratedArtifacts)
		}
		art, err := env.svc.GetArtifact(env.ctxU1, res.GeneratedArtifacts[0].ID)
		if err != nil || art.DownloadURL != "/artifacts/"+art.ID {
			t.Fatalf("GetArtifact failed: %+v err=%v", art, err)
		}
		if _, err := env.svc.GetArtifact(env.ctxU2, art.ID); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatalf("expected cross-user GetArtifact to fail, got %v", err)
		}
	} else {
		t.Log("python3 not installed on host; skipping python integration assertion")
	}

	// 2. Bash execution (script_path + args).
	if caps.Languages[LangBash].Available {
		if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, "run.sh", "#!/usr/bin/env bash\necho \"bash-ok:$1\"\necho \"hello\" > report.txt\n", "utf-8"); err != nil {
			t.Fatal(err)
		}
		res, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
			WorkspaceID: ws.ID,
			Language:    LangBash,
			ScriptPath:  "run.sh",
			Arguments:   []string{"item1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != ExecCompleted || res.ExitCode != 0 || !strings.Contains(res.Stdout, "bash-ok:item1") {
			t.Fatalf("unexpected bash execution result: %+v", res)
		}
		if len(res.GeneratedArtifacts) != 1 || res.GeneratedArtifacts[0].Filename != "report.txt" {
			t.Fatalf("expected report.txt artifact, got %+v", res.GeneratedArtifacts)
		}
	}

	// 3. Go program compilation & execution.
	if caps.Languages[LangGo].Available {
		goSrc := `package main
import (
	"fmt"
	"os"
)
func main() {
	fmt.Println("go-ok:" + os.Args[1])
	_ = os.WriteFile("go_out.csv", []byte("a,b\n1,2\n"), 0644)
}
`
		res, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
			WorkspaceID:    ws.ID,
			Language:       LangGo,
			Code:           goSrc,
			TimeoutSeconds: 90,
			Arguments:      []string{"arg42"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != ExecCompleted || res.ExitCode != 0 || !strings.Contains(res.Stdout, "go-ok:arg42") {
			t.Fatalf("unexpected go execution result: %+v", res)
		}
		if len(res.GeneratedArtifacts) != 1 || res.GeneratedArtifacts[0].Filename != "go_out.csv" {
			t.Fatalf("expected go_out.csv artifact, got %+v", res.GeneratedArtifacts)
		}
	}

	// 4. Tool Registry round-trip & error recovery (fail then fix).
	if caps.Languages[LangPython].Available {
		wsCreateRes := env.reg.Execute(env.ctxU1, "workspace_create", `{"type":"temporary"}`)
		if !wsCreateRes.OK {
			t.Fatalf("workspace_create tool failed: %s", wsCreateRes.Error)
		}
		var wsOut struct {
			WorkspaceID string `json:"workspace_id"`
		}
		if err := json.Unmarshal([]byte(wsCreateRes.Output), &wsOut); err != nil {
			t.Fatal(err)
		}
		failRes := env.reg.Execute(env.ctxU1, "code_execute", `{"workspace_id":"`+wsOut.WorkspaceID+`","language":"python","code":"raise ValueError('bad input')"}`)
		if !failRes.OK {
			t.Fatalf("expected code_execute tool to return structured failure result, got tool error: %s", failRes.Error)
		}
		var failExec ExecuteResult
		if err := json.Unmarshal([]byte(failRes.Output), &failExec); err != nil {
			t.Fatal(err)
		}
		if failExec.Status != ExecFailed || failExec.ExitCode == 0 || !strings.Contains(failExec.Stderr, "ValueError: bad input") {
			t.Fatalf("expected failed execution with stderr traceback, got %+v", failExec)
		}
		// Write corrected script and execute via script_path.
		writeRes := env.reg.Execute(env.ctxU1, "file_write", `{"workspace_id":"`+wsOut.WorkspaceID+`","path":"fix.py","content":"print('recovered')"}`)
		if !writeRes.OK {
			t.Fatalf("file_write tool failed: %s", writeRes.Error)
		}
		fixRes := env.reg.Execute(env.ctxU1, "code_execute", `{"workspace_id":"`+wsOut.WorkspaceID+`","language":"python","script_path":"fix.py"}`)
		if !fixRes.OK {
			t.Fatalf("fixed code_execute failed: %s", fixRes.Error)
		}
		var fixExec ExecuteResult
		if err := json.Unmarshal([]byte(fixRes.Output), &fixExec); err != nil {
			t.Fatal(err)
		}
		if fixExec.Status != ExecCompleted || !strings.Contains(fixExec.Stdout, "recovered") {
			t.Fatalf("expected recovered output, got %+v", fixExec)
		}
	}
}

func TestAttachmentStagingInConversationWorkspace(t *testing.T) {
	env := newTestEnv(t, nil)
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangPython].Available {
		t.Skip("python3 unavailable")
	}

	att, err := env.attStore.Save(env.ctxU1, env.convU1, "", "sales.csv", strings.NewReader("item,qty\napple,3\nbanana,7\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().Exec(`INSERT INTO messages(id, conversation_id, role, content, attachment_ids_json, created_at) VALUES (?, ?, 'user', 'analyze sales.csv', ?, ?)`,
		"msg_att_1", env.convU1, `["`+att.ID+`"]`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.StagedFiles) != 1 || ws.StagedFiles[0] != "inputs/sales.csv" {
		t.Fatalf("expected inputs/sales.csv staged, got %v", ws.StagedFiles)
	}

	res, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code: `import csv
with open("inputs/sales.csv") as f:
    total = sum(int(r["qty"]) for r in csv.DictReader(f))
print("total=" + str(total))
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ExecCompleted || !strings.Contains(res.Stdout, "total=10") {
		t.Fatalf("expected staged attachment processing total=10, got %+v", res)
	}
}

func TestTimeoutAndOutputTruncation(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.Execution.MaxOutputBytes = 4096
		cfg.Execution.DefaultTimeoutSeconds = 1
	})
	caps := requireSandboxVerified(t, env.svc)
	if !caps.Languages[LangPython].Available {
		t.Skip("python3 unavailable")
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Output truncation.
	outRes, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID: ws.ID,
		Language:    LangPython,
		Code:        `print("A" * 20000)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !outRes.Truncated || len(outRes.Stdout) > 4200 {
		t.Fatalf("expected truncated output <= 4200 bytes, got len=%d truncated=%v", len(outRes.Stdout), outRes.Truncated)
	}

	// Execution timeout.
	toRes, err := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
		WorkspaceID:    ws.ID,
		Language:       LangPython,
		Code:           `import time; time.sleep(15)`,
		TimeoutSeconds: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if toRes.Status != ExecTimedOut {
		t.Fatalf("expected ExecTimedOut, got %+v", toRes)
	}
}

func TestReservedExecutionFilenamePrefixRejected(t *testing.T) {
	env := newTestEnv(t, nil)
	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceTemporary, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, reserved := range []string{"akes_exec_evil.py", "sub/akes_exec_tmp.sh", ".akes_exec_hidden"} {
		if _, err := env.svc.WriteFile(env.ctxU1, ws.ID, reserved, "print(1)", ""); err == nil {
			t.Fatalf("expected WriteFile to reject reserved filename %q", reserved)
		}
		if _, err := env.svc.ReadFile(env.ctxU1, ws.ID, reserved, 1, 10); err == nil {
			t.Fatalf("expected ReadFile to reject reserved filename %q", reserved)
		}
		res, execErr := env.svc.ExecuteCode(env.ctxU1, ExecuteRequest{
			WorkspaceID: ws.ID,
			Language:    LangPython,
			ScriptPath:  reserved,
		})
		if execErr != nil {
			t.Fatal(execErr)
		}
		if res.Status != ExecFailed || !strings.Contains(res.Error, "reserved execution filename") {
			t.Fatalf("expected reserved filename error for %q, got %+v", reserved, res)
		}
	}
}

func TestRegistryTimeoutAlignedWithMaxTimeoutSeconds(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.Execution.MaxTimeoutSeconds = 420
	})
	got := codeExecuteTimeout(env.svc)
	want := 425 * time.Second
	if got != want {
		t.Fatalf("expected code_execute tool timeout %v when MaxTimeoutSeconds=420, got %v", want, got)
	}
}

func TestDuplicateAttachmentFilenamesPreserved(t *testing.T) {
	env := newTestEnv(t, nil)

	att1, err := env.attStore.Save(env.ctxU1, env.convU1, "", "sales.csv", strings.NewReader("v1\n"))
	if err != nil {
		t.Fatal(err)
	}
	att2, err := env.attStore.Save(env.ctxU1, env.convU1, "", "sales.csv", strings.NewReader("v2\n"))
	if err != nil {
		t.Fatal(err)
	}
	att3Same, err := env.attStore.Save(env.ctxU1, env.convU1, "", "sales.csv", strings.NewReader("v1\n"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i, id := range []string{att1.ID, att2.ID, att3Same.ID} {
		if _, err := env.store.DB().Exec(`INSERT INTO messages(id, conversation_id, role, content, attachment_ids_json, created_at) VALUES (?, ?, 'user', 'upload', ?, ?)`,
			"msg_dup_"+string(rune('1'+i)), env.convU1, `["`+id+`"]`, now); err != nil {
			t.Fatal(err)
		}
	}

	ws, err := env.svc.CreateWorkspace(env.ctxU1, WorkspaceConversation, env.convU1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.StagedFiles) != 2 || ws.StagedFiles[0] != "inputs/sales.csv" || ws.StagedFiles[1] != "inputs/"+att2.ID+"_sales.csv" {
		t.Fatalf("unexpected staged duplicate files: %v", ws.StagedFiles)
	}
	r1, err := env.svc.ReadFile(env.ctxU1, ws.ID, "inputs/sales.csv", 1, 10)
	if err != nil || strings.TrimSpace(r1.Content) != "v1" {
		t.Fatalf("expected v1 in inputs/sales.csv, got %+v (err=%v)", r1, err)
	}
	r2, err := env.svc.ReadFile(env.ctxU1, ws.ID, "inputs/"+att2.ID+"_sales.csv", 1, 10)
	if err != nil || strings.TrimSpace(r2.Content) != "v2" {
		t.Fatalf("expected v2 in disambiguated duplicate file, got %+v (err=%v)", r2, err)
	}
}
