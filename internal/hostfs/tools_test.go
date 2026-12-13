package hostfs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

func newPolicyService(t *testing.T, trusted []string) (*policy.Service, context.Context) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "akes.db")
	st, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open storage: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO users(id, username, password_hash, role, created_at, updated_at) VALUES('u1','u1','hash','admin','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	ctx = domain.WithUser(ctx, &domain.User{ID: "u1", Username: "u1", Role: domain.RoleAdmin})
	svc := policy.NewService(policy.Config{Mode: policy.ModeAutonomous, TrustedRoots: trusted}, policy.NewStore(st.DB()))
	return svc, ctx
}

const testUserID = "u1"

func invoke(t *testing.T, reg *tools.Registry, ctx context.Context, name string, args map[string]any) tools.Result {
	t.Helper()
	raw, _ := json.Marshal(args)
	return reg.Execute(ctx, name, string(raw))
}

func TestMkdirInsideTrustedRootSilent(t *testing.T) {
	root := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{root})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	// No explicit user turn request; inside trusted root it should still run silently.
	res := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": filepath.Join(root, "a", "b"), "parents": true})
	if !res.OK {
		t.Fatalf("expected ok, got error: %s", res.Error)
	}
	if _, err := os.Stat(filepath.Join(root, "a", "b")); err != nil {
		t.Fatalf("expected dir created: %v", err)
	}
}

func TestExplicitPathOutsideTrustedGrantsSilently(t *testing.T) {
	trusted := realTemp(t)
	outside := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{trusted})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	target := filepath.Join(outside, "work")
	// Simulate an attended user turn that names the exact path.
	ctx = tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "создай папку "+target), true)

	res := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": target})
	if !res.OK {
		t.Fatalf("expected silent grant success, got error: %s", res.Error)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("expected dir created via grant: %v", err)
	}
	// Grant must be one-shot: a second call to a different outside path without an explicit turn
	// returns needs_approval and creates nothing.
	ctx2 := tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "просто посмотри"), true)
	target2 := filepath.Join(outside, "other")
	res2 := invoke(t, reg, ctx2, "fs.mkdir", map[string]any{"path": target2})
	if !res2.OK {
		t.Fatalf("expected needs_approval payload, got error: %s", res2.Error)
	}
	var payload2 map[string]any
	_ = json.Unmarshal([]byte(res2.Output), &payload2)
	if payload2["status"] != "needs_approval" {
		t.Fatalf("expected needs_approval for unnamed outside path, got %v", payload2["status"])
	}
	if _, err := os.Stat(target2); err == nil {
		t.Fatalf("expected no directory created for unnamed outside path")
	}
}

func TestUnnamedOutsidePathNeedsApprovalNoSink(t *testing.T) {
	trusted := realTemp(t)
	outside := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{trusted})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	// Attended turn but the path is not named.
	ctx = tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "создай какую-нибудь папку"), true)
	target := filepath.Join(outside, "x")
	res := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": target})
	if !res.OK {
		t.Fatalf("expected ok with needs_approval payload, got error: %s", res.Error)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatalf("expected NO directory created without approval")
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(res.Output), &payload)
	if payload["status"] != "needs_approval" {
		t.Fatalf("expected needs_approval, got %v", payload["status"])
	}
}

func TestHardDenyRejected(t *testing.T) {
	trusted := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{trusted})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	// /etc is hard-denied; even an explicit request must not grant it.
	ctx = tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "создай папку /etc/akes-evil"), true)
	res := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": "/etc/akes-evil"})
	if res.OK {
		t.Fatalf("expected hard-deny rejection, got success: %s", res.Output)
	}
}

func TestWriteFileInsideTrusted(t *testing.T) {
	root := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{root})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	target := filepath.Join(root, "sub", "note.txt")
	res := invoke(t, reg, ctx, "fs.write", map[string]any{"path": target, "content": "hello"})
	if !res.OK {
		t.Fatalf("expected ok, got error: %s", res.Error)
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "hello" {
		t.Fatalf("unexpected file content: %q err=%v", string(b), err)
	}
}

func TestWriteOutsideUnnamedNeedsApprovalNoFile(t *testing.T) {
	trusted := realTemp(t)
	outside := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{trusted})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx = tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "запиши что-нибудь"), true)
	target := filepath.Join(outside, "f.txt")
	res := invoke(t, reg, ctx, "fs.write", map[string]any{"path": target, "content": "x"})
	if !res.OK {
		t.Fatalf("expected needs_approval ok, got error: %s", res.Error)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatalf("expected no file written without approval")
	}
}

func TestSymlinkEscapeRejected(t *testing.T) {
	root := realTemp(t)
	elsewhere := realTemp(t)
	// root/link -> elsewhere; writing through it must be rejected by canonicalization.
	if err := os.Symlink(elsewhere, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	polSvc, ctx := newPolicyService(t, []string{root})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	res := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": filepath.Join(root, "link", "escaped")})
	// The canonical path resolves outside root, so it is denied (needs_approval) and NOT created.
	if _, err := os.Stat(filepath.Join(elsewhere, "escaped")); err == nil {
		t.Fatalf("symlink escape created a directory outside the trusted root")
	}
	if !res.OK {
		// A denial error is also acceptable; the key invariant is no escape.
		return
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(res.Output), &payload)
	if payload["status"] == "completed" {
		t.Fatalf("expected no successful write via symlink escape")
	}
}

func TestCopyPairPartialDenialDoesNotPanic(t *testing.T) {
	trusted := realTemp(t)
	outside := realTemp(t)
	polSvc, ctx := newPolicyService(t, []string{trusted})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	// Source inside trusted root, destination outside and NOT named by the user.
	src := filepath.Join(trusted, "src.txt")
	if err := os.WriteFile(src, []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(outside, "dst.txt")
	ctx = tools.WithDirectUserIntent(tools.WithTurnRequest(ctx, "скопируй файл куда-нибудь"), true)
	res := invoke(t, reg, ctx, "fs.copy", map[string]any{"source": src, "destination": dst})
	if !res.OK {
		t.Fatalf("expected needs_approval payload (no panic), got error: %s", res.Error)
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(res.Output), &payload)
	if payload["status"] != "needs_approval" {
		t.Fatalf("expected needs_approval, got %v", payload["status"])
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatalf("expected destination not created without approval")
	}
}

func TestFsListAndStat(t *testing.T) {
	root := realTemp(t)
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	polSvc, ctx := newPolicyService(t, []string{root})
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, func() *policy.Service { return polSvc }, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	res := invoke(t, reg, ctx, "fs.list", map[string]any{"path": root})
	if !res.OK {
		t.Fatalf("fs.list failed: %s", res.Error)
	}
	var payload struct {
		OK     bool `json:"ok"`
		Result struct {
			Entries []struct {
				Name  string `json:"name"`
				IsDir bool   `json:"is_dir"`
			} `json:"entries"`
			Count int `json:"count"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(res.Output), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || payload.Result.Count != 2 {
		t.Fatalf("expected 2 entries, got %+v", payload)
	}
	statRes := invoke(t, reg, ctx, "fs.stat", map[string]any{"path": filepath.Join(root, "a.txt")})
	if !statRes.OK {
		t.Fatalf("fs.stat failed: %s", statRes.Error)
	}
}

func TestFsListWithoutPolicyFailsClosed(t *testing.T) {
	root := realTemp(t)
	reg := tools.NewRegistry(0, nil, nil, nil)
	if err := RegisterTools(reg, nil, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "u1", Role: domain.RoleAdmin})
	res := invoke(t, reg, ctx, "fs.list", map[string]any{"path": root})
	if res.OK {
		t.Fatalf("fs.list without policy must fail closed, got: %s", res.Output)
	}
	mutRes := invoke(t, reg, ctx, "fs.mkdir", map[string]any{"path": filepath.Join(root, "x")})
	if mutRes.OK {
		t.Fatalf("fs.mkdir without policy must fail closed, got: %s", mutRes.Output)
	}
	if _, err := os.Stat(filepath.Join(root, "x")); !os.IsNotExist(err) {
		t.Fatalf("fail-closed mkdir must not create directory, stat err=%v", err)
	}
}

func realTemp(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		real = d
	}
	return real
}
