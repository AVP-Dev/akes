package decision

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestParseVMStatOutput(t *testing.T) {
	sampleVMStat := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                     4202.
Pages active:                                  77183.
Pages inactive:                                75104.
Pages speculative:                               872.
Pages throttled:                                   0.
Pages wired down:                             139063.
Pages purgeable:                                   2.
"Translation faults":                     3333379870.
Pages copy-on-write:                       136016180.
Pages zero filled:                         980245038.
Pages reactivated:                        1168136653.
Pages purged:                               76959105.
File-backed pages:                             51954.
Anonymous pages:                              101205.
Pages stored in compressor:                   435491.
Pages occupied by compressor:                 192238.
`
	availMB, err := parseVMStatOutput(sampleVMStat)
	if err != nil {
		t.Fatalf("unexpected error parsing vm_stat: %v", err)
	}

	// (4202 + 75104 + 2 + 872) * 16384 / (1024*1024) = 80180 * 16384 / 1048576 = 1252 MB
	expectedMB := 1252
	if availMB != expectedMB {
		t.Errorf("expected %d MB, got %d MB", expectedMB, availMB)
	}
}

func TestAvailableRAMMB(t *testing.T) {
	ram, err := availableRAMMB()
	if err != nil && runtime.GOOS != "windows" {
		t.Logf("availableRAMMB returned error on %s: %v", runtime.GOOS, err)
	} else {
		t.Logf("availableRAMMB on %s: %d MB", runtime.GOOS, ram)
		if ram <= 0 && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") {
			t.Errorf("expected positive available RAM, got %d MB", ram)
		}
	}
}

func TestEnsurePythonRuntimeValidation(t *testing.T) {
	tmpDir := t.TempDir()
	invalidVenv := filepath.Join(tmpDir, "nonexistent-venv")

	// Empty dir should fail cleanly
	if _, err := EnsurePythonRuntime(context.Background(), ""); err == nil {
		t.Error("expected error on empty venv dir")
	}

	// If python executable already exists and is mock-validated
	mockBin := filepath.Join(invalidVenv, "bin")
	_ = os.MkdirAll(mockBin, 0o750)
	scriptPath := filepath.Join(mockBin, "python3")
	if runtime.GOOS == "windows" {
		mockBin = filepath.Join(invalidVenv, "Scripts")
		_ = os.MkdirAll(mockBin, 0o750)
		scriptPath = filepath.Join(mockBin, "python.exe")
	}

	mockScript := `#!/bin/sh
for a in "$@"; do case "$a" in *torch*safetensors*tokenizers*numpy*json*) echo '{"torch":"2.15.0+cpu","safetensors":"0.8.0","tokenizers":"0.23.3","numpy":"2.0.0"}' ;; esac; done
exit 0
`
	if err := os.WriteFile(scriptPath, []byte(mockScript), 0o755); err != nil {
		t.Fatal(err)
	}

	found, err := EnsurePythonRuntime(context.Background(), invalidVenv)
	if err != nil {
		t.Fatalf("expected existing valid environment to succeed, got: %v", err)
	}
	if found != scriptPath {
		t.Errorf("expected %q, got %q", scriptPath, found)
	}
}
