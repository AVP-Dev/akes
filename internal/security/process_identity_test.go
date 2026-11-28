package security

import (
	"os"
	"testing"
)

func TestProcessIdentityCaptureAndMismatch(t *testing.T) {
	pid := os.Getpid()
	fp, err := CaptureProcessIdentity(pid)
	if err != nil {
		t.Fatalf("CaptureProcessIdentity(%d) failed: %v", pid, err)
	}
	if fp == "" {
		t.Fatal("expected non-empty fingerprint")
	}
	if chk := VerifyProcessIdentity(pid, fp); chk != IdentityMatches {
		t.Fatalf("expected IdentityMatches for self pid, got %s", chk)
	}
	if chk := VerifyProcessIdentity(pid, fp+"-tampered"); chk != IdentityDifferentProcess {
		t.Fatalf("expected IdentityDifferentProcess for wrong fingerprint, got %s", chk)
	}
	if chk := VerifyProcessIdentity(0, fp); chk != IdentityNotRecorded {
		t.Fatalf("expected IdentityNotRecorded for zero pid, got %s", chk)
	}
	if chk := VerifyProcessIdentity(pid, ""); chk != IdentityNotRecorded {
		t.Fatalf("expected IdentityNotRecorded for empty fingerprint, got %s", chk)
	}
}

func TestBuildCleanEnvBlocksDangerousLoaderVars(t *testing.T) {
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("DYLD_INSERT_LIBRARIES", "/tmp/evil.dylib")
	t.Setenv("NODE_OPTIONS", "--require=/tmp/evil.js")
	t.Setenv("SAFE_VAR", "ok")

	env := BuildCleanEnv([]string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "NODE_OPTIONS", "SAFE_VAR"}, nil)
	for _, kv := range env {
		if kv == "LD_PRELOAD=/tmp/evil.so" || kv == "DYLD_INSERT_LIBRARIES=/tmp/evil.dylib" || kv == "NODE_OPTIONS=--require=/tmp/evil.js" {
			t.Fatalf("dangerous env var leaked into child clean env: %s", kv)
		}
	}
}
