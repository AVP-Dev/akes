package security

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestValidateWorkspaceRelPathBasics(t *testing.T) {
	root := realTempDir(t)
	for _, ok := range []string{"file.txt", "sub/dir/file.go", "./a/b"} {
		got, err := ValidateWorkspaceRelPath(root, ok, WorkspacePathOptions{})
		if err != nil {
			t.Fatalf("expected %q valid, got %v", ok, err)
		}
		if got == "" || got == "." {
			t.Fatalf("empty clean result for %q", ok)
		}
	}
}

func TestValidateWorkspaceRelPathRejectsTraversalAndAbsolute(t *testing.T) {
	root := realTempDir(t)
	for _, bad := range []string{"", ".", "..", "../secret", "a/../../secret", "/etc/passwd", `\windows\system32`} {
		if _, err := ValidateWorkspaceRelPath(root, bad, WorkspacePathOptions{}); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
	if _, err := ValidateWorkspaceRelPath(root, "", WorkspacePathOptions{}); !errors.Is(err, ErrPathRequired) {
		t.Fatalf("empty path must be ErrPathRequired, got %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "../x", WorkspacePathOptions{}); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("traversal must be ErrPathTraversal, got %v", err)
	}
}

func TestValidateWorkspaceRelPathGitScopeReservedSensitive(t *testing.T) {
	root := realTempDir(t)

	if _, err := ValidateWorkspaceRelPath(root, ".git/config", WorkspacePathOptions{ForbidGit: true}); !errors.Is(err, ErrGitMetadata) {
		t.Fatalf(".git must be ErrGitMetadata, got %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, ".git/config", WorkspacePathOptions{}); err == nil {
		t.Fatal(".git is also sensitive (sensitiveDirs) and must be rejected even without ForbidGit")
	}

	if _, err := ValidateWorkspaceRelPath(root, "src/main.go", WorkspacePathOptions{AllowedScope: []string{"lib"}, CheckScope: true}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("out-of-scope must be ErrOutOfScope, got %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "lib/main.go", WorkspacePathOptions{AllowedScope: []string{"lib"}, CheckScope: true}); err != nil {
		t.Fatalf("in-scope must pass, got %v", err)
	}

	opts := WorkspacePathOptions{ReservedPrefixes: []string{"akes_exec_", ".akes_exec_"}}
	for _, bad := range []string{"akes_exec_1.py", "sub/.akes_exec_x"} {
		if _, err := ValidateWorkspaceRelPath(root, bad, opts); !errors.Is(err, ErrReservedPath) {
			t.Fatalf("reserved %q must be ErrReservedPath, got %v", bad, err)
		}
	}
	if _, err := ValidateWorkspaceRelPath(root, "akes_notes.txt", opts); err != nil {
		t.Fatalf("non-reserved must pass, got %v", err)
	}

	for _, bad := range []string{".env", "id_rsa", "config/secrets.yaml", "x.pem"} {
		if _, err := ValidateWorkspaceRelPath(root, bad, WorkspacePathOptions{}); !errors.Is(err, ErrSensitiveFile) {
			t.Fatalf("sensitive %q must be ErrSensitiveFile, got %v", bad, err)
		}
	}
}

func TestValidateWorkspaceRelPathSymlinkEscape(t *testing.T) {
	root := realTempDir(t)
	outside := realTempDir(t)
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "escape/secret.txt", WorkspacePathOptions{}); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("symlink escape must be ErrPathTraversal, got %v", err)
	}
	// Internal symlink to a regular in-root file stays valid.
	if err := os.WriteFile(filepath.Join(root, "real.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real.txt"), filepath.Join(root, "alias.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "alias.txt", WorkspacePathOptions{}); err != nil {
		t.Fatalf("internal symlink must pass, got %v", err)
	}
}

func TestValidateWorkspaceRelPathSymlinkToSensitiveAndGit(t *testing.T) {
	root := realTempDir(t)
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "alias-env.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "alias-env.txt", WorkspacePathOptions{}); !errors.Is(err, ErrSensitiveFile) {
		t.Fatalf("symlink to sensitive must be ErrSensitiveFile, got %v", err)
	}
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitDir, filepath.Join(root, "git-alias")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ValidateWorkspaceRelPath(root, "git-alias/config", WorkspacePathOptions{ForbidGit: true}); !errors.Is(err, ErrGitMetadata) {
		t.Fatalf("symlink into .git must be ErrGitMetadata, got %v", err)
	}
}

func TestOpenRootNoFollow(t *testing.T) {
	root := realTempDir(t)
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRootNoFollow(sub)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Stat("."); err != nil {
		t.Fatalf("opened root must be usable: %v", err)
	}

	if _, err := OpenRootNoFollow("relative/path"); err == nil {
		t.Fatal("relative root must be rejected")
	}
	if _, err := OpenRootNoFollow(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing root must error")
	}
}

func TestOpenRootNoFollowRejectsSymlinkedComponent(t *testing.T) {
	root := realTempDir(t)
	outside := realTempDir(t)
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := OpenRootNoFollow(link); err == nil {
		t.Fatal("symlinked root must be rejected")
	} else if !errors.Is(err, ErrRootContainsSymlink) && !strings.Contains(err.Error(), "symlink") && !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("symlinked root must be rejected as symlink escape, got %v", err)
	}
	if _, err := OpenRootNoFollow(filepath.Join(link, "sub")); err == nil {
		t.Fatal("path through symlinked component must error")
	}
}
