package terminal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScopedFileCommandsStayUnderRootAndRejectSymlinks(t *testing.T) {
	base := t.TempDir()
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "approved")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, code, err := executeScopedFileCommand(context.Background(), "touch", []string{"escape/should-not-exist"}, []string{root}, base); err == nil || code == 0 {
		t.Fatalf("expected symlink escape to be rejected, code=%d err=%v", code, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatalf("symlink target was modified: %v", err)
	}
	if _, code, err := executeScopedFileCommand(context.Background(), "mkdir", []string{"--", filepath.Join(root, "new")}, []string{root}, base); err != nil || code != 0 {
		t.Fatalf("scoped mkdir failed, code=%d err=%v", code, err)
	}
	if _, code, err := executeScopedFileCommand(context.Background(), "touch", []string{"--", filepath.Join(root, "new", "file.txt")}, []string{root}, base); err != nil || code != 0 {
		t.Fatalf("scoped touch failed, code=%d err=%v", code, err)
	}
	if _, code, err := executeScopedFileCommand(context.Background(), "rm", []string{"-rf", "--", root}, []string{root}, base); err == nil || code == 0 {
		t.Fatalf("permission root itself must not be removable, code=%d err=%v", code, err)
	}
}
