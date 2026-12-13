package terminal

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

func adminCtx() context.Context {
	return domain.WithUser(context.Background(), &domain.User{ID: "term-admin", Role: domain.RoleAdmin})
}

func testRegistry(t *testing.T, mode string) *tools.Registry {
	t.Helper()
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterTools(reg, filepath.Join(t.TempDir(), "terminal"), mode); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestReadOnlyRejectsShellAndUnsafeArguments(t *testing.T) {
	reg := testRegistry(t, "read-only")
	for _, args := range []string{
		`{"command":"sh","args":["-c","id"]}`,
		`{"command":"df","args":["-h; id"]}`,
		`{"command":"df","args":["-h","/etc"]}`,
	} {
		if res := reg.Execute(adminCtx(), "terminal_exec", args); res.OK {
			t.Fatalf("unsafe command accepted: %s", args)
		}
	}
}

func TestDisabledRejectsEveryCommand(t *testing.T) {
	reg := testRegistry(t, "disabled")
	if res := reg.Execute(adminCtx(), "terminal_exec", `{"command":"uname","args":["-a"]}`); res.OK {
		t.Fatal("disabled terminal executed command")
	}
}

func TestReadOnlyExecReturnsOriginalOutputAndProcessMetadata(t *testing.T) {
	reg := testRegistry(t, "read-only")
	res := reg.Execute(adminCtx(), "terminal_exec", `{"command":"uname","args":["-a"]}`)
	if !res.OK {
		t.Fatalf("terminal_exec failed: %s", res.Error)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(res.Output), &got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "completed" || got["exit_code"].(float64) != 0 || got["pid"].(float64) <= 0 || got["output"] == "" {
		t.Fatalf("missing command evidence: %#v", got)
	}
	statusArgs, _ := json.Marshal(map[string]string{"process_id": got["process_id"].(string)})
	status := reg.Execute(adminCtx(), "terminal_status", string(statusArgs))
	if !status.OK {
		t.Fatalf("terminal_status failed: %s", status.Error)
	}
}

func TestAllowedDiagnostics_Extended(t *testing.T) {
	if !allowed("du", []string{"-sh", "/mnt/storage"}) {
		t.Fatal("expected du -sh /mnt/storage to be allowed")
	}
	if allowed("du", []string{"-sh", "/mnt/../etc"}) {
		t.Fatal("expected traversal path in du to be blocked")
	}
	if allowed("du", []string{"-sh", "/app/.env"}) {
		t.Fatal("expected sensitive .env path in du to be blocked")
	}
	if allowed("systemctl", []string{"restart", "akes.service"}) {
		t.Fatal("expected mutating systemctl restart to be blocked in read-only mode")
	}
}

func TestAllowedLS(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"-la"},
		{"/mnt/storage/work"},
		{"-la", "/mnt/storage/work"},
		{"-lah", "/mnt/storage/work"},
		{"-l", "-a", "/mnt/storage/work"},
		{"/mnt/storage/work", "-lh"},
	} {
		if !allowed("ls", args) {
			t.Fatalf("expected ls %v to be allowed", args)
		}
	}
	for _, args := range [][]string{
		{"--all", "/mnt/storage/work"},
		{"-la", "/app/.env"},
		{"-la", "/mnt/../etc"},
		{"/mnt/a", "/mnt/b"},
	} {
		if allowed("ls", args) {
			t.Fatalf("expected ls %v to be blocked", args)
		}
	}
	for _, args := range [][]string{
		nil,
		{"-h"},
		{"-h", "/mnt/storage"},
		{"-hT", "/mnt/storage/work"},
	} {
		if !allowed("df", args) {
			t.Fatalf("expected df %v to be allowed", args)
		}
	}
	if allowed("df", []string{"-h", "/app/.env"}) {
		t.Fatal("expected df on .env to be blocked")
	}
}

func TestReadOnlyExecParsesUnsplitCommand(t *testing.T) {
	reg := testRegistry(t, "read-only")
	res := reg.Execute(adminCtx(), "terminal_exec", `{"command":"uname -a"}`)
	if !res.OK {
		t.Fatalf("terminal_exec failed for unsplit command: %s", res.Error)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(res.Output), &got); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "completed" || got["exit_code"].(float64) != 0 {
		t.Fatalf("expected successful execution of unsplit command: %#v", got)
	}
}
