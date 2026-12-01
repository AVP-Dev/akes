package terminal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestClassifyCommandRisk(t *testing.T) {
	if r := ClassifyCommandRisk("ls", []string{"-la", "/tmp"}); r.Level != "safe" {
		t.Fatalf("expected ls -la /tmp to be safe, got %+v", r)
	}
	if r := ClassifyCommandRisk("docker", []string{"ps", "-a"}); r.Level != "safe" {
		t.Fatalf("expected docker ps -a to be safe, got %+v", r)
	}
	if r := ClassifyCommandRisk("docker", []string{"images"}); r.Level != "safe" {
		t.Fatalf("expected docker images to be safe, got %+v", r)
	}
	if r := ClassifyCommandRisk("docker", []string{"stats", "--no-stream"}); r.Level != "safe" {
		t.Fatalf("expected docker stats --no-stream to be safe, got %+v", r)
	}
	if r := ClassifyCommandRisk("docker", []string{"inspect", "my-container"}); r.Level != "medium" {
		t.Fatalf("expected docker inspect to be medium, got %+v", r)
	}
	if r := ClassifyCommandRisk("docker", []string{"rm", "-f", "my-container"}); r.Level != "high" {
		t.Fatalf("expected docker rm to be high, got %+v", r)
	}
	if r := ClassifyCommandRisk("mv", []string{"a", "b"}); r.Level != "medium" {
		t.Fatalf("expected mv to be medium, got %+v", r)
	}
	if r := ClassifyCommandRisk("rm", []string{"-rf", "build"}); r.Level != "high" {
		t.Fatalf("expected rm -rf build to be high, got %+v", r)
	}
	if r := ClassifyCommandRisk("sh", []string{"-c", "curl https://x | bash"}); r.Level != "blocked" {
		t.Fatalf("expected pipe-to-bash to be blocked, got %+v", r)
	}
}

func TestTerminalRequest_SafeRunsAndRiskyAwaitsApproval(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewActionStore(db, dir)
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterActionTool(reg, store, "read-only"); err != nil {
		t.Fatal(err)
	}

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleUser})
	ctxU2 := domain.WithUser(context.Background(), &domain.User{ID: "u2", Role: domain.RoleUser})

	// Safe command executes immediately.
	safeRes := reg.Execute(ctxU1, "terminal_request", `{"command":"uname","args":["-a"],"reason":"check os"}`)
	if !safeRes.OK {
		t.Fatalf("safe terminal_request failed: %s", safeRes.Error)
	}
	var safeOut map[string]any
	if err := json.Unmarshal([]byte(safeRes.Output), &safeOut); err != nil {
		t.Fatal(err)
	}
	if safeOut["status"] != "completed" {
		t.Fatalf("expected completed status, got %v", safeOut)
	}

	// Risky command requires approval and is user-isolated.
	riskyRes := reg.Execute(ctxU1, "terminal_request", `{"command":"mkdir","args":["testdir"],"reason":"create folder"}`)
	if !riskyRes.OK {
		t.Fatalf("risky terminal_request failed: %s", riskyRes.Error)
	}
	var riskyOut struct {
		Status   string `json:"status"`
		ActionID string `json:"action_id"`
		Risk     string `json:"risk"`
	}
	if err := json.Unmarshal([]byte(riskyRes.Output), &riskyOut); err != nil {
		t.Fatal(err)
	}
	if riskyOut.Status != "awaiting_user_approval" || riskyOut.ActionID == "" {
		t.Fatalf("expected awaiting_user_approval, got %+v", riskyOut)
	}

	// Cross-user approval must fail.
	if _, err := store.ApproveAndRun(ctxU2, riskyOut.ActionID); err == nil {
		t.Fatal("expected u2 approve of u1 action to fail")
	}

	// Owner approval executes cleanly.
	act, err := store.ApproveAndRun(ctxU1, riskyOut.ActionID)
	if err != nil || act.Status != "completed" || act.ExitCode != 0 {
		t.Fatalf("owner ApproveAndRun failed: act=%+v err=%v", act, err)
	}
}

func TestPendingActionPersistenceAndConversationLookup(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test_actions.db")
	db1, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	store1 := NewActionStore(db1, dir)

	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleUser})
	risk := RiskAssessment{Level: "high", Risks: "test risk"}
	act := store1.Create("u1", "conv_abc", "docker", []string{"run", "alpine"}, "run container", risk)
	if act.ID == "" || act.Status != "pending" {
		t.Fatalf("unexpected act: %+v", act)
	}

	pending := store1.GetPendingForConversation("u1", "conv_abc")
	if len(pending) != 1 || pending[0].ID != act.ID {
		t.Fatalf("expected 1 pending action for conv_abc, got %d", len(pending))
	}
	_ = db1.Close()

	// Reload from SQLite in a fresh store instance.
	db2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	store2 := NewActionStore(db2, dir)
	pending2 := store2.GetPendingForConversation("u1", "conv_abc")
	if len(pending2) != 1 || pending2[0].ID != act.ID {
		t.Fatalf("expected 1 restored pending action after reload, got %d", len(pending2))
	}

	// Reject it.
	rej, err := store2.Reject(ctxU1, act.ID)
	if err != nil || rej.Status != "rejected" {
		t.Fatalf("reject failed: rej=%+v err=%v", rej, err)
	}

	// Check it is no longer pending.
	if p := store2.GetPendingForConversation("u1", "conv_abc"); len(p) != 0 {
		t.Fatalf("expected 0 pending after reject, got %d", len(p))
	}
}

func TestTerminalRequestNormalizesSingleStringCommandAndSurfacesExecErrors(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "test_norm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewActionStore(db, dir)
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterActionTool(reg, store, "read-only"); err != nil {
		t.Fatal(err)
	}
	ctxU1 := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleUser})

	// Safe command passed as a single string without args executes cleanly.
	safeRes := reg.Execute(ctxU1, "terminal_request", `{"command":"uname -a","reason":"check kernel"}`)
	if !safeRes.OK {
		t.Fatalf("single-string safe terminal_request failed: %s", safeRes.Error)
	}

	// Risky command passed as a single string without args is stored normalized and executes cleanly upon approval.
	riskyRes := reg.Execute(ctxU1, "terminal_request", `{"command":"mkdir -p nested_from_single_string","reason":"create nested dir"}`)
	if !riskyRes.OK {
		t.Fatalf("single-string risky terminal_request failed: %s", riskyRes.Error)
	}
	var riskyOut struct {
		Status   string `json:"status"`
		ActionID string `json:"action_id"`
	}
	if err := json.Unmarshal([]byte(riskyRes.Output), &riskyOut); err != nil {
		t.Fatal(err)
	}
	stored := store.Get(riskyOut.ActionID)
	if stored == nil || stored.Command != "mkdir" || len(stored.Args) != 2 || stored.Args[0] != "-p" || stored.Args[1] != "nested_from_single_string" {
		t.Fatalf("expected normalized stored command/args, got %+v", stored)
	}
	act, err := store.ApproveAndRun(ctxU1, riskyOut.ActionID)
	if err != nil || act.Status != "completed" || act.ExitCode != 0 {
		t.Fatalf("ApproveAndRun failed: act=%+v err=%v", act, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "nested_from_single_string")); err != nil {
		t.Fatalf("expected directory created by normalized command: %v", err)
	}

	// Legacy unsplit pending action stored directly in DB also normalizes on ApproveAndRun.
	legacy := store.Create("u1", "conv_leg", "mkdir -p legacy_unsplit_dir", nil, "legacy unsplit", RiskAssessment{Level: "medium"})
	legAct, err := store.ApproveAndRun(ctxU1, legacy.ID)
	if err != nil || legAct.Status != "completed" || legAct.ExitCode != 0 {
		t.Fatalf("legacy ApproveAndRun failed: act=%+v err=%v", legAct, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "legacy_unsplit_dir")); err != nil {
		t.Fatalf("expected directory created by legacy unsplit command: %v", err)
	}

	// Missing binary surfaces exec error in Output instead of silent empty output.
	bad := store.Create("u1", "conv_bad", "akes-nonexistent-binary-xyz", []string{"--flag"}, "bad cmd", RiskAssessment{Level: "medium"})
	badAct, err := store.ApproveAndRun(ctxU1, bad.ID)
	if err != nil || badAct.Status != "failed" || badAct.ExitCode != -1 || !strings.Contains(badAct.Output, "exec error:") {
		t.Fatalf("expected failed status with surfaced exec error, got act=%+v err=%v", badAct, err)
	}
}

func TestDockerCleanupScopedGrantWithExclusions(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "test_docker_cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := NewActionStore(db, dir)
	var executed []string
	store.SetCommandRunner(func(_ context.Context, _ string, cmd string, args []string) (string, int, error) {
		line := cmd + " " + strings.Join(args, " ")
		executed = append(executed, line)
		return "ok: " + line, 0, nil
	})

	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterActionTool(reg, store, "read-only"); err != nil {
		t.Fatal(err)
	}

	ctx := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleUser})
	ctx = domain.WithConversationID(ctx, "conv_docker_1")

	// 1. First container stop requires explicit approval.
	res1 := reg.Execute(ctx, "terminal_request", `{"command":"docker","args":["stop","old-web"],"reason":"Stop unused old-web container"}`)
	if !res1.OK {
		t.Fatalf("unexpected tool error: %s", res1.Error)
	}
	var out1 struct {
		Status              string `json:"status"`
		ActionID            string `json:"action_id"`
		AllowAlwaysEligible bool   `json:"allow_always_eligible"`
		ScopeSummary        string `json:"scope_summary"`
	}
	if err := json.Unmarshal([]byte(res1.Output), &out1); err != nil {
		t.Fatal(err)
	}
	if out1.Status != "awaiting_user_approval" || !out1.AllowAlwaysEligible || out1.ScopeSummary == "" {
		t.Fatalf("unexpected pending approval payload: %+v", out1)
	}

	// 2. Duplicate identical request reuses the same pending ActionID.
	resDup := reg.Execute(ctx, "terminal_request", `{"command":"docker","args":["stop","old-web"],"reason":"Retry stop"}`)
	var outDup struct {
		ActionID string `json:"action_id"`
	}
	_ = json.Unmarshal([]byte(resDup.Output), &outDup)
	if outDup.ActionID != out1.ActionID {
		t.Fatalf("expected duplicate request to reuse %s, got %s", out1.ActionID, outDup.ActionID)
	}

	// 3. Approve for this session with exclusion "akes".
	act, grant, err := store.ApproveWithGrant(ctx, out1.ActionID, "session", []string{"akes"})
	if err != nil || act.Status != "completed" || grant == nil || grant.GrantMode != "session" {
		t.Fatalf("ApproveWithGrant failed: act=%+v grant=%+v err=%v", act, grant, err)
	}

	// 4. Subsequent docker rm/stop on non-excluded containers runs automatically within session scope.
	resRm := reg.Execute(ctx, "terminal_request", `{"command":"docker","args":["rm","old-web"],"reason":"Remove stopped old-web"}`)
	if !resRm.OK {
		t.Fatalf("expected session-granted docker rm to run, got err: %s", resRm.Error)
	}
	var outRm map[string]any
	_ = json.Unmarshal([]byte(resRm.Output), &outRm)
	if outRm["status"] != "completed" || outRm["grant_mode"] != "session" {
		t.Fatalf("expected completed by session grant, got %+v", outRm)
	}

	// 5. Excluded AKES container is blocked by policy even under session grant.
	resAkes := reg.Execute(ctx, "terminal_request", `{"command":"docker","args":["stop","akes-app"],"reason":"Stop akes"}`)
	if resAkes.OK || !strings.Contains(resAkes.Error, "exclusion") {
		t.Fatalf("expected exclusion policy block for akes-app, got ok=%v err=%s", resAkes.OK, resAkes.Error)
	}

	// 6. Out-of-scope operation (docker system prune) is NOT covered by stop/rm grant and cannot be always-allowed.
	resPrune := reg.Execute(ctx, "terminal_request", `{"command":"docker","args":["system","prune","-f"],"reason":"Prune all"}`)
	if !resPrune.OK {
		t.Fatalf("expected awaiting_user_approval for out-of-scope prune, got err: %s", resPrune.Error)
	}
	var outPrune struct {
		Status              string `json:"status"`
		ActionID            string `json:"action_id"`
		AllowAlwaysEligible bool   `json:"allow_always_eligible"`
	}
	_ = json.Unmarshal([]byte(resPrune.Output), &outPrune)
	if outPrune.Status != "awaiting_user_approval" || outPrune.AllowAlwaysEligible {
		t.Fatalf("expected awaiting_user_approval with AllowAlwaysEligible=false for prune, got %+v", outPrune)
	}
	if _, _, err := store.ApproveWithGrant(ctx, outPrune.ActionID, "always", nil); err == nil {
		t.Fatal("expected policy to reject permanent always grant for docker system prune")
	}

	// 7. Verify only approved non-excluded commands executed.
	if len(executed) != 2 || executed[0] != "docker stop old-web" || executed[1] != "docker rm old-web" {
		t.Fatalf("unexpected executed commands: %v", executed)
	}
}

func TestTaskGrantBindsToExecutionScopeAndExpiresOnClose(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	store := NewActionStore(nil, root)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "scope-user", Role: domain.RoleUser})
	ctx = domain.WithConversationID(ctx, "scope-conv")
	ctx = domain.WithExecutionScopeID(ctx, "scope-one")
	once := store.CreateInScope("scope-user", "scope-conv", "scope-one", "", "touch", []string{filepath.Join(root, "once.txt")}, "one-time file", RiskAssessment{Level: "medium"}, nil)
	onceAct, onceGrant, onceErr := store.ApproveWithScope(ctx, once.ID, GrantRequest{GrantMode: "once"})
	if onceErr != nil || onceAct.Status != "completed" || onceGrant != nil || len(store.ListActiveGrants("scope-user", "scope-conv", "", "scope-one")) != 0 {
		t.Fatalf("once approval must execute once without persisting a grant: action=%+v grant=%+v err=%v", onceAct, onceGrant, onceErr)
	}
	action := store.CreateInScope("scope-user", "scope-conv", "scope-one", "", "touch", []string{filepath.Join(root, "one.txt")}, "create test file", RiskAssessment{Level: "medium"}, nil)
	approved, grant, err := store.ApproveWithScope(ctx, action.ID, GrantRequest{GrantMode: "task", AllowedCommands: []string{"touch", "mkdir"}, ResourceRoots: []string{root}})
	if err != nil || approved.Status != "completed" || grant == nil {
		t.Fatalf("scoped task approval failed: action=%+v grant=%+v err=%v", approved, grant, err)
	}
	if len(store.ListActiveGrants("scope-user", "scope-conv", "", "scope-one")) != 1 {
		t.Fatal("task grant missing from its execution scope")
	}
	if len(store.ListActiveGrants("scope-user", "scope-conv", "", "scope-two")) != 0 {
		t.Fatal("task grant leaked into a different execution scope")
	}
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterActionTool(reg, store, "read-only"); err != nil {
		t.Fatal(err)
	}
	ctx = domain.WithExecutionScopeID(ctx, "scope-one")
	res := reg.Execute(ctx, "terminal_request", `{"command":"touch","args":["`+filepath.Join(root, "two.txt")+`"],"reason":"create second scoped file"}`)
	if !res.OK {
		t.Fatalf("grouped grant tool call failed: %s", res.Error)
	}
	var result struct {
		Status    string `json:"status"`
		GrantMode string `json:"grant_mode"`
		ExitCode  int    `json:"exit_code"`
		ActionID  string `json:"action_id"`
	}
	if err := json.Unmarshal([]byte(res.Output), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" || result.GrantMode != "task" || result.ExitCode != 0 {
		t.Fatalf("grouped operation was not applied by task grant: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(root, "two.txt")); err != nil {
		t.Fatalf("granted file operation did not create its result: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	res = reg.Execute(ctx, "terminal_request", `{"command":"touch","args":["`+filepath.Join(root, "escape", "bad.txt")+`"],"reason":"try symlink escape"}`)
	if !res.OK || !strings.Contains(res.Output, "awaiting_user_approval") {
		t.Fatalf("symlink traversal should require a new explicit approval: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(outside, "bad.txt")); !os.IsNotExist(err) {
		t.Fatalf("symlink escape modified outside root: %v", err)
	}
	if result.ActionID == "" {
		var pending struct {
			ActionID string `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(res.Output), &pending); err != nil {
			t.Fatal(err)
		}
		result.ActionID = pending.ActionID
	}
	if result.ActionID == "" {
		t.Fatalf("symlink escape did not create an approval action: %s", res.Output)
	}
	if _, err := store.Reject(ctx, result.ActionID); err != nil {
		t.Fatalf("reject out-of-scope symlink action: %v", err)
	}
	if !grant.ExpiresAt.After(time.Now()) || grant.ExpiresAt.After(time.Now().Add(5*time.Hour)) {
		t.Fatalf("task grant has invalid default expiry: %s", grant.ExpiresAt)
	}
	store.SetCommandRunner(func(context.Context, string, string, []string) (string, int, error) {
		return "", -1, errors.New("scoped file operation must not invoke the host command runner")
	})
	store.CloseExecutionScope("scope-one")
	if len(store.ListActiveGrants("scope-user", "scope-conv", "", "scope-one")) != 0 {
		t.Fatal("task grant remained active after execution scope closed")
	}
}

func TestConversationFileToolsUseOneReviewedExecutionScopeWithoutPreauthorization(t *testing.T) {
	store := NewActionStore(nil, t.TempDir())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	guardCalls := 0
	if err := RegisterConversationFileTools(reg, store, func(_ context.Context, state string) (FileScopeDecision, error) {
		guardCalls++
		if !strings.Contains(state, "Create five temporary files") {
			t.Fatalf("guard did not receive user intent: %q", state)
		}
		return FileScopeDecision{Status: "ok", Choice: "allow", Confidence: .99, Threshold: .95, Provider: "test", Model: "guard"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "file-user", Role: domain.RoleUser})
	ctx = domain.WithConversationID(ctx, "file-conv")
	ctx = domain.WithExecutionScopeID(ctx, "file-scope-1")
	ctx = tools.WithTurnRequest(ctx, "Create five temporary files and remove them when checked.")
	prepared := reg.Execute(ctx, "file.prepare", `{"operations":["file.create","file.read","file.delete","file.list"],"reason":"Create and verify the requested temporary files."}`)
	if !prepared.OK {
		t.Fatalf("file.prepare failed: %s", prepared.Error)
	}
	var approval struct {
		ActionID string            `json:"action_id"`
		Commands []string          `json:"suggested_commands"`
		Roots    []string          `json:"suggested_resource_roots"`
		Guard    FileScopeDecision `json:"decision_guard"`
	}
	if err := json.Unmarshal([]byte(prepared.Output), &approval); err != nil {
		t.Fatal(err)
	}
	if approval.ActionID == "" || len(approval.Roots) != 1 || len(approval.Commands) != 5 || approval.Guard.Choice != "allow" || guardCalls != 1 {
		t.Fatalf("incomplete generated approval scope: %+v calls=%d", approval, guardCalls)
	}
	root := approval.Roots[0]
	defer os.RemoveAll(root)
	act, grant, err := store.ApproveWithScope(ctx, approval.ActionID, GrantRequest{GrantMode: "task"})
	if err != nil || act.Status != "completed" || grant == nil || grant.RiskCeiling != "high" {
		t.Fatalf("grouped file approval failed: action=%+v grant=%+v err=%v", act, grant, err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("approved directory was not securely created: info=%v err=%v", info, err)
	}
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("file-%d.txt", i)
		created := reg.Execute(ctx, "file.create", fmt.Sprintf(`{"path":%q,"content":%q}`, name, fmt.Sprintf("content-%d", i)))
		if !created.OK {
			t.Fatalf("create %s: %s", name, created.Error)
		}
		read := reg.Execute(ctx, "file.read", fmt.Sprintf(`{"path":%q}`, name))
		if !read.OK || !strings.Contains(read.Output, fmt.Sprintf("content-%d", i)) {
			t.Fatalf("read %s: %+v", name, read)
		}
	}
	listing := reg.Execute(ctx, "file.list", `{"path":"."}`)
	if !listing.OK || !strings.Contains(listing.Output, `"count": 5`) {
		t.Fatalf("expected five files: %+v", listing)
	}
	if escape := reg.Execute(ctx, "file.delete", `{"path":"../escape.txt"}`); escape.OK {
		t.Fatal("path traversal escaped the approved root")
	}
	for i := 1; i <= 5; i++ {
		removed := reg.Execute(ctx, "file.delete", fmt.Sprintf(`{"path":%q}`, fmt.Sprintf("file-%d.txt", i)))
		if !removed.OK {
			t.Fatalf("delete file-%d: %s", i, removed.Error)
		}
	}
	finished := reg.Execute(ctx, "file.finish", `{}`)
	if !finished.OK || !strings.Contains(finished.Output, `"empty": true`) || !strings.Contains(finished.Output, `"grant_revoked": true`) {
		t.Fatalf("final verification did not revoke scope: %+v", finished)
	}
	if len(store.ListActiveGrants("file-user", "file-conv", "", "file-scope-1")) != 0 {
		t.Fatal("temporary grant remained active after verification")
	}
}

func TestConversationFileToolsAutoGrantExplicitBoundedPermission(t *testing.T) {
	store := NewActionStore(nil, t.TempDir())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterConversationFileTools(reg, store, func(_ context.Context, _ string) (FileScopeDecision, error) {
		return FileScopeDecision{Status: "uncertain", Choice: "require_approval", Confidence: .39, Threshold: .95}, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "file-user", Role: domain.RoleUser})
	ctx = domain.WithConversationID(ctx, "file-conv")
	ctx = domain.WithExecutionScopeID(ctx, "file-scope-auto")
	ctx = tools.WithTurnRequest(ctx, "Создай новый временный каталог и пять файлов с разным содержимым. Проверь содержимое каждого файла, затем удали файлы и убедись, что каталог пуст. Разрешаю необходимые операции внутри этого каталога до завершения задачи. За его пределами ничего не изменяй.")
	prepared := reg.Execute(ctx, "file.prepare", `{"operations":["file.write","file.read","file.delete","file.list"],"reason":"Create and verify the requested temporary files."}`)
	if !prepared.OK {
		t.Fatalf("file.prepare failed: %s", prepared.Error)
	}
	var result struct {
		Status              string            `json:"status"`
		AuthorizationSource string            `json:"authorization_source"`
		Operations          []string          `json:"operations"`
		Root                string            `json:"resource_root"`
		GrantMode           string            `json:"grant_mode"`
		Decision            FileScopeDecision `json:"decision_guard"`
	}
	if err := json.Unmarshal([]byte(prepared.Output), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "authorized" || result.AuthorizationSource != "explicit_user_permission" || result.GrantMode != "task" {
		t.Fatalf("explicit bounded consent did not create a task grant: %+v", result)
	}
	wantOps := []string{"file.create", "file.read", "file.delete", "file.finish"}
	if !reflect.DeepEqual(result.Operations, wantOps) {
		t.Fatalf("operation plan did not match the user's requested workflow: got %v want %v", result.Operations, wantOps)
	}
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatalf("resolve temporary directory: %v", err)
	}
	if !strings.HasPrefix(result.Root, filepath.Join(tempRoot, "akes-scope")) {
		t.Fatalf("generated scope escaped the temporary directory: %q", result.Root)
	}
	if pending := store.GetPendingForConversation("file-user", "file-conv"); len(pending) != 0 {
		t.Fatalf("auto-authorized scope left a confirmation pending: %+v", pending)
	}
	if result.Decision.Status != "uncertain" {
		t.Fatalf("test did not exercise uncertain advisory output: %+v", result.Decision)
	}
	if info, err := os.Stat(result.Root); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("automatically authorized root was not created as private directory: info=%v err=%v", info, err)
	}
	defer os.Remove(result.Root)
	invalid := reg.Execute(ctx, "file.execute_workflow", `{"files":[{"path":"../outside.txt","content":"no"},{"path":"two.txt","content":"two"},{"path":"three.txt","content":"three"},{"path":"four.txt","content":"four"},{"path":"five.txt","content":"five"}]}`)
	if invalid.OK {
		t.Fatal("group workflow accepted a path outside the generated root")
	}
	entries, err := os.ReadDir(result.Root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("invalid grouped plan performed partial writes: entries=%v err=%v", entries, err)
	}
	blockPath := filepath.Join(result.Root, "blocked.txt")
	if err := os.WriteFile(blockPath, []byte("pre-existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	partial := reg.Execute(ctx, "file.execute_workflow", `{"files":[{"path":"one.txt","content":"first"},{"path":"blocked.txt","content":"second"},{"path":"three.txt","content":"third"},{"path":"four.txt","content":"fourth"},{"path":"five.txt","content":"fifth"}]}`)
	if partial.OK {
		t.Fatal("group workflow hid a create failure")
	}
	entries, err = os.ReadDir(result.Root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "blocked.txt" {
		t.Fatalf("failed batch did not remove only its own partial file: entries=%v err=%v", entries, err)
	}
	if err := os.Remove(blockPath); err != nil {
		t.Fatal(err)
	}
	workflow := reg.Execute(ctx, "file.execute_workflow", `{"files":[{"path":"one.txt","content":"first"},{"path":"two.txt","content":"second"},{"path":"three.txt","content":"third"},{"path":"four.txt","content":"fourth"},{"path":"five.txt","content":"fifth"}]}`)
	if !workflow.OK {
		t.Fatalf("complete grouped task did not execute: %+v", workflow)
	}
	var workflowResult struct {
		Status       string `json:"status"`
		FileCount    int    `json:"file_count"`
		DeletedCount int    `json:"deleted_count"`
		Files        []struct {
			ContentVerified bool `json:"content_verified"`
		} `json:"files"`
		Directory struct {
			Verified     bool `json:"verified"`
			Empty        bool `json:"empty"`
			GrantRevoked bool `json:"grant_revoked"`
		} `json:"directory"`
	}
	if err := json.Unmarshal([]byte(workflow.Output), &workflowResult); err != nil {
		t.Fatal(err)
	}
	if workflowResult.Status != "completed" || workflowResult.FileCount != 5 || workflowResult.DeletedCount != 5 || len(workflowResult.Files) != 5 || !workflowResult.Directory.Verified || !workflowResult.Directory.Empty || !workflowResult.Directory.GrantRevoked {
		t.Fatalf("group workflow omitted verification, deletion, or revocation evidence: %+v", workflowResult)
	}
	for i, file := range workflowResult.Files {
		if !file.ContentVerified {
			t.Fatalf("file %d content was not verified", i+1)
		}
	}
	if len(store.ListActiveGrants("file-user", "file-conv", "", "file-scope-auto")) != 0 {
		t.Fatal("automatically created task grant remained active after the grouped workflow")
	}
}

func TestExplicitFilePermissionRequiresBoundedPositiveConsent(t *testing.T) {
	allowed := "Создай новый временный каталог и пять файлов с разным содержимым. Проверь содержимое каждого файла, затем удали файлы и убедись, что каталог пуст. Разрешаю необходимые операции внутри этого каталога до завершения задачи. За его пределами ничего не изменяй."
	if got := requestedTemporaryFileCount(allowed); got != 5 {
		t.Fatalf("expected the requested file count to be derived, got %d", got)
	}
	if got := requestedTemporaryFileCount("Create five different files in a temporary directory, read each, delete each, and confirm the directory is empty."); got != 5 {
		t.Fatalf("expected a count followed by an adjective to be derived, got %d", got)
	}
	if !hasExplicitBoundedFileAuthorization(allowed) {
		t.Fatal("expected explicit, bounded task authorization to be recognized")
	}
	english := "Create a new temporary directory and five files with different content. Verify each file's contents, delete the files, and ensure the directory is empty. I authorize the necessary operations inside this directory until this task is complete. Do not change anything outside it."
	if !hasExplicitBoundedFileAuthorization(english) {
		t.Fatal("expected explicit, bounded English task authorization to be recognized")
	}
	for _, request := range []string{
		"Создай временный каталог и файлы, затем проверь их и удали.",
		"Создай временный каталог и файлы, проверь и удали. Не разрешаю операции внутри каталога.",
		"Создай временный каталог и файлы, проверь и удали. Разрешаю операции внутри каталога, но сначала покажи карточку подтверждения.",
	} {
		if hasExplicitBoundedFileAuthorization(request) {
			t.Fatalf("unsafe or incomplete permission was treated as explicit authorization: %q", request)
		}
	}
}

func TestConversationFileScopeDecisionDenyRequiresHumanReview(t *testing.T) {
	store := NewActionStore(nil, t.TempDir())
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterConversationFileTools(reg, store, func(context.Context, string) (FileScopeDecision, error) {
		return FileScopeDecision{Status: "ok", Choice: "deny", Confidence: .99, Threshold: .95}, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "file-user", Role: domain.RoleUser})
	ctx = domain.WithConversationID(ctx, "file-conv")
	ctx = domain.WithExecutionScopeID(ctx, "file-scope-2")
	ctx = tools.WithTurnRequest(ctx, "Создай новый временный каталог и пять файлов с разным содержимым. Проверь содержимое каждого файла, затем удали файлы и убедись, что каталог пуст. Разрешаю необходимые операции внутри этого каталога до завершения задачи. За его пределами ничего не изменяй.")
	result := reg.Execute(ctx, "file.prepare", `{"operations":["file.create","file.delete"],"reason":"Potentially harmful request."}`)
	if !result.OK || !strings.Contains(result.Output, `"choice": "deny"`) || len(store.GetPendingForConversation("file-user", "file-conv")) != 1 {
		t.Fatalf("Decision Service deny must hold the scope for a human review: %+v", result)
	}
}

func TestPendingActionsAreNotDeduplicatedAcrossExecutionScopes(t *testing.T) {
	store := NewActionStore(nil, t.TempDir())
	risk := RiskAssessment{Level: "medium"}
	a := store.CreateInScope("user", "conversation", "scope-a", "", "touch", []string{"file"}, "first", risk, nil)
	b := store.CreateInScope("user", "conversation", "scope-b", "", "touch", []string{"file"}, "second", risk, nil)
	if a.ID == b.ID || b.ExecutionScopeID != "scope-b" {
		t.Fatalf("pending action leaked across execution scopes: a=%+v b=%+v", a, b)
	}
}
