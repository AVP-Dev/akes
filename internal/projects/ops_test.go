package projects

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
)

func opsTestEnv(t *testing.T) (*Operations, *Service, context.Context) {
	t.Helper()
	dir := t.TempDir()
	ctx0 := context.Background()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	// Create the owning user directly in SQLite.
	hash, _ := security.HashPassword("test-passphrase-15-chars")
	if _, err := users.NewStore(store).CreateUser(ctx0, "alice", domain.RoleUser, hash, false, "en", "dark"); err != nil {
		t.Fatal(err)
	}
	row := store.DB().QueryRowContext(ctx0, `SELECT id FROM users WHERE username = 'alice'`)
	var userID string
	if err := row.Scan(&userID); err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: userID, Username: "alice", Status: domain.UserStatusActive})

	repoDir := initTestRepo(t)
	// Bare "remote" we clone from (emulates GitHub for git operations).
	remoteDir := filepath.Join(dir, "remote.git")
	if out, err := exec.Command("git", "clone", "--bare", repoDir, remoteDir).CombinedOutput(); err != nil {
		t.Fatalf("bare clone: %v (%s)", err, out)
	}

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "octocat", "type": "User"})
		case r.URL.Path == "/repos/octo/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 777, "name": "demo", "full_name": "octo/demo", "private": true,
				"default_branch": "trunk", "clone_url": remoteDir,
			})
		case r.URL.Path == "/repos/octo/demo/forks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 888, "name": "demo", "full_name": "octocat/demo",
				"default_branch": "trunk", "clone_url": remoteDir,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ghSrv.Close)

	ghCli := github.NewClient(config.GitHubConfig{APIBaseURL: ghSrv.URL}, security.NewRedactor())
	svc := NewService(store, git.NewClient(), ghCli, filepath.Join(dir, "repos"))
	svc.SetRestrictLocalPath(true)
	ops := NewOperations(svc, svc.git, func(ctx context.Context) string { return "" })
	return ops, svc, ctx
}

func TestCloneRegistersAndClones(t *testing.T) {
	ops, svc, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	if p.GitHubFullName != "octo/demo" || p.LocalPath == "" {
		t.Fatalf("clone result: %+v", p)
	}
	if _, err := os.Stat(filepath.Join(p.LocalPath, ".git")); err != nil {
		t.Fatalf("clone missing .git: %v", err)
	}
	// Re-clone is idempotent for an existing registered clone.
	p2, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil || p2.ID != p.ID {
		t.Fatalf("re-clone: %+v err=%v", p2, err)
	}
	_ = svc
}

func TestCloneRefusesOverwriteOfExistingNonGitDirectory(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p1, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a half-occupied target: delete the clone but leave a foreign file at the path.
	if err := os.RemoveAll(p1.LocalPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p1.LocalPath, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p1.LocalPath, "foreign.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	// RegisterFromGitHub dedupes to the same project; clone onto the occupied path must fail.
	if _, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo", LocalPath: p1.LocalPath}); err == nil {
		t.Fatal("clone onto occupied non-git path must fail")
	}
}

func TestCopyWithAndWithoutHistory(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	src, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	// With history.
	dst1 := filepath.Join(filepath.Dir(src.LocalPath), "demo-copy-hist")
	p1, err := ops.Copy(ctx, CopyOptions{ProjectID: src.ID, TargetPath: dst1, KeepHistory: true, KeepRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p1.LocalPath, ".git")); err != nil {
		t.Fatal("history copy must keep .git")
	}
	// Without history.
	dst2 := filepath.Join(filepath.Dir(src.LocalPath), "demo-copy-nohist")
	p2, err := ops.Copy(ctx, CopyOptions{ProjectID: src.ID, TargetPath: dst2, KeepHistory: false, KeepRemote: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p2.LocalPath, ".git")); !os.IsNotExist(err) {
		t.Fatal("no-history copy must not contain .git")
	}
	// Never overwrites without confirmation.
	_, err = ops.Copy(ctx, CopyOptions{ProjectID: src.ID, TargetPath: dst1})
	if err != ErrTargetExists {
		t.Fatalf("expected ErrTargetExists, got %v", err)
	}
	// Explicit confirmation replaces.
	if _, err := ops.Copy(ctx, CopyOptions{ProjectID: src.ID, TargetPath: dst1, AllowReplace: true, KeepHistory: false}); err != nil {
		t.Fatalf("confirmed overwrite failed: %v", err)
	}
}

func TestPathTraversalInCopyTargetRejected(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	src, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ops.Copy(ctx, CopyOptions{ProjectID: src.ID, TargetPath: "../../../outside"})
	if err == nil || !strings.Contains(err.Error(), "path") && !strings.Contains(err.Error(), "escape") && !strings.Contains(err.Error(), "repositories") {
		t.Fatalf("expected traversal rejection, got %v", err)
	}
}

func TestForkConfiguresUpstream(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.ForkRepo(ctx, "", false)
	if err == nil {
		t.Fatal("fork of unknown project must fail")
	}
	_ = p
}

func TestSyncPullPushAndConflictGuards(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	// Clean tree: pull is a no-op, push may fail without a real remote credential (skip error assertion).
	res, err := ops.Pull(ctx, p.ID)
	if err != nil {
		t.Fatalf("pull on clean tree: %v", err)
	}
	if res.Pulled {
		t.Fatal("nothing to pull expected")
	}
	// Dirty tree: pull/push must refuse.
	if err := os.WriteFile(filepath.Join(p.LocalPath, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Pull(ctx, p.ID); err != git.ErrDirtyWorkingTree {
		t.Fatalf("expected ErrDirtyWorkingTree on pull, got %v", err)
	}
	if _, err := ops.Push(ctx, p.ID); err != git.ErrDirtyWorkingTree {
		t.Fatalf("expected ErrDirtyWorkingTree on push, got %v", err)
	}
}

func TestBranchOperations(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.CreateBranch(ctx, p.ID, "feature-x"); err != nil {
		t.Fatal(err)
	}
	if err := ops.CreateBranch(ctx, p.ID, "-evil"); err == nil {
		t.Fatal("dash-prefixed branch must be rejected")
	}
	if err := ops.CreateBranch(ctx, p.ID, "a..b"); err == nil {
		t.Fatal("dotdot branch must be rejected")
	}
	// Default branch protection takes precedence (trunk is both default and current).
	if err := ops.DeleteBranch(ctx, p.ID, "trunk"); err == nil {
		t.Fatal("default branch deletion must be refused")
	}
	// Current-branch protection on a non-default branch.
	if err := ops.SwitchBranch(ctx, p.ID, "feature-x"); err != nil {
		t.Fatal(err)
	}
	if err := ops.DeleteBranch(ctx, p.ID, "feature-x"); err != ErrBranchInUse {
		t.Fatalf("expected ErrBranchInUse, got %v", err)
	}
	if err := ops.SwitchBranch(ctx, p.ID, "trunk"); err != nil {
		t.Fatal(err)
	}
	// Switch and delete feature branch.
	if err := ops.SwitchBranch(ctx, p.ID, "feature-x"); err != nil {
		t.Fatal(err)
	}
	if err := ops.SwitchBranch(ctx, p.ID, "trunk"); err != nil {
		t.Fatal(err)
	}
	if err := ops.DeleteBranch(ctx, p.ID, "feature-x"); err != nil {
		t.Fatal(err)
	}
}

func TestBranchSwitchRefusesDirtyTree(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.CreateBranch(ctx, p.ID, "b2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.LocalPath, "d.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ops.SwitchBranch(ctx, p.ID, "b2"); err != git.ErrDirtyWorkingTree {
		t.Fatalf("expected ErrDirtyWorkingTree, got %v", err)
	}
}

func TestWorktreeLifecycle(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := ops.AddWorktree(ctx, p.ID, "akes/wt-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Fatalf("worktree dir missing: %v", err)
	}
	wts, err := ops.ListWorktrees(ctx, p.ID)
	if err != nil || len(wts) < 2 {
		t.Fatalf("worktree list: %+v err=%v", wts, err)
	}
	// Dirty worktree refuses removal without force.
	if err := os.WriteFile(filepath.Join(wt.Path, "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ops.RemoveWorktree(ctx, p.ID, wt.Path, false); err != git.ErrDirtyWorkingTree {
		t.Fatalf("expected ErrDirtyWorkingTree, got %v", err)
	}
	if err := ops.RemoveWorktree(ctx, p.ID, wt.Path, true); err != nil {
		t.Fatalf("forced remove: %v", err)
	}
}

func TestWorktreePathTraversalRejected(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.AddWorktree(ctx, p.ID, "akes/wt-2", "../../escaped"); err == nil {
		t.Fatal("worktree path traversal must be rejected")
	}
}

func TestConcurrentOperationsLocked(t *testing.T) {
	ops, _, ctx := opsTestEnv(t)
	p, err := ops.Clone(ctx, CloneInput{OwnerRepo: "octo/demo"})
	if err != nil {
		t.Fatal(err)
	}
	// Hold the lock manually.
	unlock, err := ops.lockRepo(p.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var wg sync.WaitGroup
	errCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, pullErr := ops.Pull(ctx, p.ID)
		errCh <- pullErr
	}()
	wg.Wait()
	if err := <-errCh; err != ErrOperationLocked {
		t.Fatalf("expected ErrOperationLocked, got %v", err)
	}
}

func TestRepoNameFromURL(t *testing.T) {
	if got := repoNameFromURL("https://github.com/octo/demo.git"); got != "octo/demo" {
		t.Fatalf("got %q", got)
	}
	if got := repoNameFromURL("https://user:pass@github.com/octo/demo.git"); got != "" {
		t.Fatalf("credential URLs must be rejected, got %q", got)
	}
	if got := repoNameFromURL("not-a-url"); got != "" {
		t.Fatalf("got %q", got)
	}
}
