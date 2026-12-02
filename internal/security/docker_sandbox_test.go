package security

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestWrapCommandDockerMountsAndEnvNormalization(t *testing.T) {
	binDir := t.TempDir()
	dockerName := "docker"
	if runtime.GOOS == "windows" {
		dockerName = "docker.cmd"
	}
	if err := os.WriteFile(filepath.Join(binDir, dockerName), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ws := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "gocache")

	res, err := WrapCommand(SandboxSpec{
		Mode:         string(SandboxDocker),
		WorkspaceDir: ws,
		ExecID:       "exec_1",
		MaxMemoryMB:  256,
		MaxProcesses: 64,
		ContainerMounts: []ContainerMount{
			{HostPath: cacheDir, ContainerPath: "/gocache"},
		},
		ExtraEnv: map[string]string{
			"GOCACHE":     "/gocache",
			"GOTOOLCHAIN": "local",
			"PATH":        "C:\\Windows\\System32",
		},
	}, "go", []string{"run", "./script.go"})
	if err != nil {
		t.Fatalf("WrapCommand docker: %v", err)
	}
	defer res.Cleanup()

	if res.Binary != "docker" {
		t.Fatalf("expected docker binary, got %q", res.Binary)
	}
	wantMount := resolveRealPath(cacheDir) + ":/gocache"
	if !slices.Contains(res.Args, wantMount) {
		t.Fatalf("expected container mount %q in args %v", wantMount, res.Args)
	}
	if !slices.Contains(res.Args, "GOCACHE=/gocache") || !slices.Contains(res.Args, "GOTOOLCHAIN=local") {
		t.Fatalf("expected GOCACHE and GOTOOLCHAIN in docker args %v", res.Args)
	}
	if !slices.Contains(res.Args, "TMPDIR=/tmp") || !slices.Contains(res.Args, "--network=none") || !slices.Contains(res.Args, "--cap-drop=ALL") {
		t.Fatalf("missing required container hardening flags in %v", res.Args)
	}
	for _, a := range res.Args {
		if strings.Contains(a, "C:\\Windows") {
			t.Fatalf("host PATH leaked into docker container args: %v", res.Args)
		}
	}

	if got := dockerSafeContainerTarget(`C:\Users\alice\cache`, 0); got != "/mnt/akes-extra-0" {
		t.Fatalf("expected sanitized container path for Windows host path, got %q", got)
	}
}

func TestIsAllowedExtraROPathAllowsOnlyVerifiedGoToolchainUnderHome(t *testing.T) {
	home := t.TempDir()
	realHome := resolveRealPath(home)
	secretDir := filepath.Join(realHome, "private-notes")
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if isAllowedExtraROPath(secretDir, "", "", realHome) {
		t.Fatalf("expected arbitrary directory inside $HOME to be rejected: %s", secretDir)
	}

	fakeGoRoot := filepath.Join(realHome, "hostedtoolcache", "go", "1.26.11", "arm64")
	if err := os.MkdirAll(filepath.Join(fakeGoRoot, "src", "fmt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fakeGoRoot, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeGoRoot, "bin", "go"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !isAllowedExtraROPath(fakeGoRoot, "", "", realHome) {
		t.Fatalf("expected verified Go toolchain dir inside $HOME to be allowed read-only: %s", fakeGoRoot)
	}
}
