package execution

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestWorkspaceToolboxSecurityPatchingAndExec(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dataDir
	cfg.ResolveStoragePaths()
	if err := cfg.EnsureStorageDirs(); err != nil {
		t.Fatal(err)
	}
	if security.DetectSandbox("auto") == "" {
		cfg.Execution.SandboxMode = "none"
		cfg.Execution.AllowUnisolated = true
	}

	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	gitCli := git.NewClient()
	projSvc := projects.NewService(store, gitCli, nil, cfg.Storage.RepositoriesDir)
	aprSvc := approvals.NewService(store)
	taskSvc := tasks.NewService(store, aprSvc)
	redactor := security.NewRedactor("SUPER_SECRET_API_KEY_123")

	repoDir, baseSHA := initRepoForExecTest(t)
	ctx := context.Background()
	proj, err := projSvc.Register(ctx, projects.RegisterInput{
		Name:      "ToolboxProj",
		LocalPath: repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	allowUniso := security.DetectSandbox("auto") == ""
	tsk, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
		ProjectID:       proj.ID,
		Title:           "Toolbox ops",
		Description:     "Exercise confined tools",
		AllowedScope:    []string{"src"},
		BaseCommitSHA:   baseSHA,
		AssignedAgent:   "native",
		AllowUnisolated: allowUniso,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unapproved task -> EXECUTE write tools MUST fail closed via TaskPermissionPolicy
	tb, err := NewWorkspaceToolbox(cfg, "", store, aprSvc, gitCli, redactor, tsk, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.ExecMgr.KillAll()

	unapprovedRes := tb.Registry.Execute(ctx, "fs.create", `{"path":"src/new.go","content":"package main"}`)
	if unapprovedRes.OK || !strings.Contains(unapprovedRes.Error, "denied") {
		t.Fatalf("expected unapproved fs.create denied, got %+v", unapprovedRes)
	}

	// Grant EXECUTE approval
	if _, err := taskSvc.ApproveAndEnqueue(ctx, tsk.ID, "admin", "ok", allowUniso); err != nil {
		t.Fatal(err)
	}

	// 1. Create file -> fails if repeated
	resCreate := tb.Registry.Execute(ctx, "fs.create", `{"path":"src/calc.go","content":"package main\nfunc Add(a, b int) int { return a - b }\n"}`)
	if !resCreate.OK {
		t.Fatalf("fs.create failed: %+v", resCreate)
	}
	if resDup := tb.Registry.Execute(ctx, "fs.create", `{"path":"src/calc.go","content":"x"}`); resDup.OK {
		t.Fatalf("expected duplicate fs.create to fail")
	}

	// 2. Read returns exact sha256; apply_patch updates targeted snippet; stale hash fails
	resRead := tb.Registry.Execute(ctx, "fs.read", `{"path":"src/calc.go"}`)
	if !resRead.OK {
		t.Fatalf("fs.read failed: %+v", resRead)
	}
	var readObj struct {
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal([]byte(resRead.Output), &readObj)
	if readObj.SHA256 == "" {
		t.Fatalf("expected sha256 in fs.read output: %s", resRead.Output)
	}

	staleWrite := tb.Registry.Execute(ctx, "fs.write", `{"path":"src/calc.go","content":"oops","expected_sha256":"0000"}`)
	if staleWrite.OK || !strings.Contains(staleWrite.Error, "expected_sha256") {
		t.Fatalf("expected hash mismatch failure, got %+v", staleWrite)
	}

	patchArgs, _ := json.Marshal(map[string]any{
		"path":            "src/calc.go",
		"expected_sha256": readObj.SHA256,
		"edits": []map[string]any{{
			"old_text": "return a - b",
			"new_text": "return a + b",
		}},
	})
	resPatch := tb.Registry.Execute(ctx, "fs.apply_patch", string(patchArgs))
	if !resPatch.OK {
		t.Fatalf("fs.apply_patch failed: %+v", resPatch)
	}
	gotBytes, _ := os.ReadFile(filepath.Join(repoDir, "src", "calc.go"))
	if !strings.Contains(string(gotBytes), "return a + b") {
		t.Fatalf("patched content mismatch: %q", string(gotBytes))
	}

	// 3. Path traversal, symlink escape, .git tamper, sensitive path, and allowed_scope boundaries
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("secret"), 0o600)
	_ = os.Symlink(outsideFile, filepath.Join(repoDir, "src", "escape.txt"))
	_ = os.WriteFile(filepath.Join(repoDir, ".env"), []byte("API_KEY=123\n"), 0o600)

	blockedCases := []struct {
		name string
		tool string
		args string
	}{
		{"traversal", "fs.write", `{"path":"../pwn.txt","content":"bad"}`},
		{"outside_scope", "fs.create", `{"path":"docs/readme.md","content":"bad"}`},
		{"git_config", "fs.write", `{"path":".git/config","content":"bad"}`},
		{"sensitive_env", "fs.read", `{"path":".env"}`},
		{"symlink_escape_read", "fs.read", `{"path":"src/escape.txt"}`},
		{"symlink_escape_write", "fs.write", `{"path":"src/escape.txt","content":"bad"}`},
	}
	for _, bc := range blockedCases {
		res := tb.Registry.Execute(ctx, bc.tool, bc.args)
		if res.OK {
			t.Fatalf("%s (%s) unexpectedly succeeded: %+v", bc.name, bc.tool, res)
		}
	}

	// 4. mkdir, move, delete within allowed_scope
	if r := tb.Registry.Execute(ctx, "fs.mkdir", `{"path":"src/sub"}`); !r.OK {
		t.Fatalf("fs.mkdir failed: %+v", r)
	}
	if r := tb.Registry.Execute(ctx, "fs.move", `{"from_path":"src/calc.go","to_path":"src/sub/calc.go"}`); !r.OK {
		t.Fatalf("fs.move failed: %+v", r)
	}
	if r := tb.Registry.Execute(ctx, "fs.delete", `{"path":"src/sub/calc.go"}`); !r.OK {
		t.Fatalf("fs.delete failed: %+v", r)
	}

	// 5. Sandboxed exec.run allowlist & background cancel
	if r := tb.Registry.Execute(ctx, "exec.run", `{"tool":"sh","args":["-c","id"]}`); r.OK {
		t.Fatalf("expected non-allowlisted 'sh' rejected")
	}
	if r := tb.Registry.Execute(ctx, "exec.run", `{"tool":"echo","args":["hello-sandbox"]}`); !r.OK || !strings.Contains(r.Output, "hello-sandbox") {
		t.Fatalf("expected allowlisted echo inside sandbox to succeed, got %+v", r)
	}

	bg := tb.Registry.Execute(ctx, "exec.run", `{"tool":"python3","args":["-c","import time; time.sleep(20)"],"background":true}`)
	if bg.OK {
		var bgRes struct {
			ExecID string `json:"exec_id"`
		}
		_ = json.Unmarshal([]byte(bg.Output), &bgRes)
		if bgRes.ExecID != "" {
			time.Sleep(100 * time.Millisecond)
			can := tb.Registry.Execute(ctx, "exec.cancel", `{"exec_id":"`+bgRes.ExecID+`"}`)
			if !can.OK || !strings.Contains(can.Output, "cancelled") {
				t.Fatalf("expected exec.cancel to mark cancelled, got %+v", can)
			}
		}
	}

	// 6. Verify Conversation Access filter hides AccessExecute tools
	readOnlyReg := tools.NewRegistry(65536, nil, redactor, store)
	_ = readOnlyReg.Register(tools.Tool{Name: "memory.search", AccessLevel: domain.AccessRead, Handler: func(ctx context.Context, args map[string]any) (any, error) { return nil, nil }})
	_ = readOnlyReg.Register(tools.Tool{Name: "fs.write", AccessLevel: domain.AccessExecute, Handler: func(ctx context.Context, args map[string]any) (any, error) { return nil, nil }})
	convDefs := readOnlyReg.DefinitionsForAccess(domain.AccessRead, domain.AccessPrepare)
	if len(convDefs) != 1 || convDefs[0].Function.Name != "memory.search" {
		t.Fatalf("expected DefinitionsForAccess to filter out EXECUTE tools, got %+v", convDefs)
	}
}
