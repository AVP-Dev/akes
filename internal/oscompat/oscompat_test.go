package oscompat

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAvailableDiskBytesAndUsage(t *testing.T) {
	dir := t.TempDir()
	free, err := AvailableDiskBytes(filepath.Join(dir, "nonexistent", "child"))
	if err != nil {
		t.Fatalf("AvailableDiskBytes: %v", err)
	}
	if free <= 0 {
		t.Fatalf("expected positive free disk bytes, got %d", free)
	}
	total, avail, err := DiskUsage(dir)
	if err != nil {
		t.Fatalf("DiskUsage: %v", err)
	}
	if total == 0 || avail == 0 || avail > total {
		t.Fatalf("unexpected DiskUsage total=%d avail=%d", total, avail)
	}
}

func TestAcquireFileLockExclusive(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "akes.lock")
	l1, err := AcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("first AcquireFileLock failed: %v", err)
	}
	if _, err := AcquireFileLock(lockPath); err == nil {
		_ = l1.Release()
		t.Fatalf("expected second AcquireFileLock to fail while lock held")
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}
	l2, err := AcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("re-acquire after release failed: %v", err)
	}
	_ = l2.Release()
}

func TestResolveDesktopDirs(t *testing.T) {
	cfgDir, dataDir, err := ResolveDesktopDirs("AKES")
	if err != nil {
		t.Fatalf("ResolveDesktopDirs: %v", err)
	}
	if !filepath.IsAbs(cfgDir) || !filepath.IsAbs(dataDir) {
		t.Fatalf("expected absolute desktop dirs, got cfg=%q data=%q", cfgDir, dataDir)
	}
	if !strings.Contains(strings.ToLower(cfgDir), "akes") || !strings.Contains(strings.ToLower(dataDir), "akes") {
		t.Fatalf("expected app name in paths, got cfg=%q data=%q", cfgDir, dataDir)
	}
}

func TestProcessTreeConfigureAndStartTime(t *testing.T) {
	if st := ProcessStartTime(context.Background(), os.Getpid()); st == "" && (runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows") {
		t.Fatalf("expected non-empty process start time on %s", runtime.GOOS)
	}
	if !IsProcessAlive(os.Getpid()) && (runtime.GOOS == "darwin" || runtime.GOOS == "linux" || runtime.GOOS == "windows") {
		t.Fatalf("expected current PID to report alive")
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(context.Background(), "cmd", "/c", "echo", "ok")
	} else {
		cmd = exec.CommandContext(context.Background(), "sh", "-c", "echo ok")
	}
	ConfigureProcessGroupCancel(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start command: %v", err)
	}
	tree := AttachProcessTree(cmd)
	defer tree.Release()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait command: %v", err)
	}
}
