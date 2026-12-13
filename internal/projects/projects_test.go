package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, out)
		}
	}
	run("init", "-b", "trunk")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=do-not-read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "main.go")
	run("commit", "-m", "initial commit")
	return dir
}

func TestWorkspaceAreasAreUserScopedAndPathDerived(t *testing.T) {
	base := t.TempDir()
	store, err := storage.Open(filepath.Join(base, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	repoRoot := filepath.Join(base, "repositories")
	svc := NewService(store, nil, nil, repoRoot)
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "user-a"})

	area, err := svc.CreateWorkspaceArea(ctx, "Work")
	if err != nil {
		t.Fatal(err)
	}
	if area.Name != "Work" || area.Path != filepath.Join(repoRoot, "user-a", "Work") {
		t.Fatalf("unexpected area: %+v", area)
	}
	if _, err := svc.CreateWorkspaceArea(ctx, "../other-user"); err == nil {
		t.Fatal("expected traversal-like area name to be rejected")
	}
	if _, err := svc.CreateWorkspaceArea(ctx, "Work"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected existing area to be preserved, got %v", err)
	}
	areas, err := svc.ListWorkspaceAreas(ctx)
	if err != nil || len(areas) != 1 || areas[0].Name != "Work" {
		t.Fatalf("unexpected areas: %+v err=%v", areas, err)
	}
	if got := svc.workspaceArea(ctx, filepath.Join(repoRoot, "user-a", "Work", "app")); got != "Work" {
		t.Fatalf("nested project should group under Work, got %q", got)
	}
	if got := svc.workspaceArea(ctx, filepath.Join(repoRoot, "user-a", "app")); got != "General" {
		t.Fatalf("root-level project should remain General, got %q", got)
	}
	otherCtx := domain.WithUser(context.Background(), &domain.User{ID: "user-b"})
	if got := svc.workspaceArea(otherCtx, filepath.Join(repoRoot, "user-a", "Work", "app")); got != "Other" {
		t.Fatalf("cross-user path must not be assigned to an area, got %q", got)
	}
	if _, err := svc.ListWorkspaceAreas(context.Background()); err == nil {
		t.Fatal("expected unauthenticated area listing to fail")
	}
}

func TestProjectSyncDirtyProtectionAndFSTools(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	repoDir := initTestRepo(t)
	gitCli := git.NewClient()
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/octo/demo" {
			_ = json.NewEncoder(w).Encode(github.Repository{
				ID:            4242,
				Name:          "demo",
				FullName:      "octo/demo",
				DefaultBranch: "trunk",
				CloneURL:      "https://example.invalid/octo/demo.git",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	ghCli := github.NewClient(config.GitHubConfig{APIBaseURL: ghSrv.URL}, security.NewRedactor())
	svc := NewService(store, gitCli, ghCli, filepath.Join(dir, "repos"))

	ctx := context.Background()
	p, err := svc.Register(ctx, RegisterInput{
		Name:      "LocalDemo",
		LocalPath: repoDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.DefaultBranch != "trunk" {
		t.Fatalf("expected detected branch 'trunk' instead of assuming main/master, got %q", p.DefaultBranch)
	}

	// Dirty working tree (untracked .env) must be reported by SyncStatus without touching files
	synced, st, syncErr := svc.SyncStatus(ctx, p.ID)
	if !errors.Is(syncErr, git.ErrDirtyWorkingTree) || !st.Dirty || synced.LastSyncSHA == "" {
		t.Fatalf("expected ErrDirtyWorkingTree with pinned SHA, got err=%v st=%+v sha=%q", syncErr, st, synced.LastSyncSHA)
	}

	// Register from GitHub preserves numeric repo ID
	ghProj, err := svc.RegisterFromGitHub(ctx, "octo/demo")
	if err != nil || ghProj.GitHubRepoID != 4242 {
		t.Fatalf("expected github_repo_id=4242, got %+v err=%v", ghProj, err)
	}

	// Tool Registry read-only fs.* checks
	reg := tools.NewRegistry(65536, nil, security.NewRedactor(), store)
	if err := RegisterTools(reg, svc, gitCli, ghCli); err != nil {
		t.Fatal(err)
	}

	ctx = domain.WithUser(ctx, &domain.User{ID: domain.UserIDFromContext(ctx), Role: domain.RoleAdmin})
	// Reading main.go succeeds with line numbers
	res := reg.Execute(ctx, "fs.read", `{"project_id":"`+p.ID+`","path":"main.go"}`)
	if !res.OK || !strings.Contains(res.Output, "1: package main") {
		t.Fatalf("expected fs.read to read main.go, got %+v", res)
	}

	// Reading .env or path traversal is denied
	envRes := reg.Execute(ctx, "fs.read", `{"project_id":"`+p.ID+`","path":".env"}`)
	if envRes.OK || !strings.Contains(envRes.Error, "sensitive") {
		t.Fatalf("expected .env to be blocked, got %+v", envRes)
	}
	travRes := reg.Execute(ctx, "fs.read", `{"project_id":"`+p.ID+`","path":"../secret.txt"}`)
	if travRes.OK {
		t.Fatalf("expected path traversal to fail, got %+v", travRes)
	}

	// project.fs_list lists the project tree recursively and hides sensitive entries.
	listRes := reg.Execute(ctx, "project.fs_list", `{"project_id":"`+p.ID+`"}`)
	if !listRes.OK || !strings.Contains(listRes.Output, "main.go") || strings.Contains(listRes.Output, ".env") {
		t.Fatalf("expected project.fs_list to list main.go without .env, got %+v", listRes)
	}
	// Host-style fs.list schema (path) must not be accepted by the project tool.
	if badRes := reg.Execute(ctx, "project.fs_list", `{"path":"`+repoDir+`"}`); badRes.OK {
		t.Fatalf("project.fs_list must require project_id, got %+v", badRes)
	}

	// Internal symlink pointing to .env must also be blocked by fs.read and fs.metadata
	if err := os.Symlink(filepath.Join(repoDir, ".env"), filepath.Join(repoDir, "alias.txt")); err == nil {
		symRes := reg.Execute(ctx, "fs.read", `{"project_id":"`+p.ID+`","path":"alias.txt"}`)
		if symRes.OK {
			t.Fatalf("expected symlink to .env to be blocked, got %+v", symRes)
		}
		metaRes := reg.Execute(ctx, "fs.metadata", `{"project_id":"`+p.ID+`","path":"alias.txt"}`)
		if metaRes.OK {
			t.Fatalf("expected symlink metadata to .env to be blocked, got %+v", metaRes)
		}
	}

	// Auto-load AGENTS.md from LocalPath when explicit p.RulesMD is empty
	if err := os.WriteFile(filepath.Join(repoDir, "AGENTS.md"), []byte("# Project Rules\nAlways run go test ./..."), 0o644); err != nil {
		t.Fatal(err)
	}
	pCtx, err := svc.GetProjectContext(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pCtx.Rules, "Always run go test ./...") {
		t.Fatalf("expected GetProjectContext to auto-load AGENTS.md, got %q", pCtx.Rules)
	}

	// Symlink escaping LocalPath for AGENTS.md must be ignored safely by os.OpenInRoot
	outsideAgents := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(outsideAgents, []byte("OUTSIDE SECRET RULE"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(repoDir, "AGENTS.md"))
	if err := os.Symlink(outsideAgents, filepath.Join(repoDir, "AGENTS.md")); err == nil {
		pCtxEsc, err := svc.GetProjectContext(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pCtxEsc.Rules != "" {
			t.Fatalf("expected escaping symlink AGENTS.md to be rejected, got %q", pCtxEsc.Rules)
		}
	}
}
