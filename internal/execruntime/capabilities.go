package execruntime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/security"
)

// ProbeOptions configures host capability verification for local code execution.
type ProbeOptions struct {
	Enabled         bool
	SandboxRequired bool
	SandboxBackend  string // "auto", "bwrap", "sandbox-exec", "docker", "none"
	AllowUnisolated bool
	NetworkAccess   bool
	DockerImage     string
	DataDir         string
	ConfigPath      string
}

// ProbeCapabilities inspects the current host OS, sandbox backends, and language runtimes.
// Sandbox availability is verified by executing an actual minimal sandboxed probe rather than
// relying solely on binary existence.
func ProbeCapabilities(ctx context.Context, opts ProbeOptions) CapabilityReport {
	backendReq := strings.ToLower(strings.TrimSpace(opts.SandboxBackend))
	if backendReq == "" {
		backendReq = "auto"
	}
	report := CapabilityReport{
		ExecutionEnabled: opts.Enabled,
		HostOS:           runtime.GOOS,
		HostArch:         runtime.GOARCH,
		SandboxRequired:  opts.SandboxRequired,
		SandboxRequested: backendReq,
		NetworkAccess:    opts.NetworkAccess,
		Languages:        make(map[Language]RuntimeCapability, 3),
	}

	report.Languages[LangPython] = probePython(ctx)
	report.Languages[LangGo] = probeGo(ctx)
	report.Languages[LangBash] = probeBash(ctx)

	if !opts.Enabled {
		report.SandboxBackend = "disabled"
		report.SandboxError = ErrDisabled.Error()
		return report
	}

	backend, verified, sbErr := probeSandbox(ctx, backendReq, opts)
	report.SandboxBackend = backend
	report.SandboxVerified = verified
	if sbErr != nil {
		report.SandboxError = sbErr.Error()
	}

	if opts.SandboxRequired {
		report.ExecutionAvailable = verified && backend != "" && backend != string(security.SandboxNone)
	} else {
		report.ExecutionAvailable = verified || (backend == string(security.SandboxNone) && opts.AllowUnisolated)
	}
	switch {
	case backend == string(security.SandboxDocker) && verified:
		report.CgroupBackend = "docker"
	case runtime.GOOS == "linux" && verified && probeSystemdCgroup(ctx):
		report.CgroupBackend = "systemd-user-scope"
	case report.ExecutionAvailable:
		report.CgroupBackend = "host-watchdog"
	}
	return report
}

func probeSandbox(ctx context.Context, requested string, opts ProbeOptions) (string, bool, error) {
	switch requested {
	case "none":
		if opts.SandboxRequired || !opts.AllowUnisolated {
			return string(security.SandboxNone), false, ErrSandboxBlocked
		}
		return string(security.SandboxNone), false, nil
	case "bwrap", "sandbox-exec", "docker":
		if err := verifySandboxKind(ctx, security.SandboxKind(requested), opts); err != nil {
			return requested, false, err
		}
		return requested, true, nil
	case "auto":
		var candidates []security.SandboxKind
		switch runtime.GOOS {
		case "linux":
			candidates = []security.SandboxKind{security.SandboxBwrap, security.SandboxDocker}
		case "darwin":
			candidates = []security.SandboxKind{security.SandboxSandboxExec, security.SandboxDocker}
		default:
			candidates = []security.SandboxKind{security.SandboxDocker}
		}
		var errs []string
		for _, kind := range candidates {
			if err := verifySandboxKind(ctx, kind, opts); err == nil {
				return string(kind), true, nil
			} else {
				errs = append(errs, fmt.Sprintf("%s: %v", kind, err))
			}
		}
		if !opts.SandboxRequired && opts.AllowUnisolated {
			return string(security.SandboxNone), false, nil
		}
		return "none", false, fmt.Errorf("%w (%s)", ErrSandboxBlocked, strings.Join(errs, "; "))
	default:
		return requested, false, fmt.Errorf("unsupported sandbox backend %q", requested)
	}
}

func verifySandboxKind(ctx context.Context, kind security.SandboxKind, opts ProbeOptions) error {
	if security.DetectSandbox(string(kind)) != kind {
		return fmt.Errorf("backend binary unavailable on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if kind == security.SandboxDocker {
		infoCmd := exec.CommandContext(probeCtx, "docker", "info", "--format", "{{.ServerVersion}}")
		if out, err := infoCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("docker daemon unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		img := strings.TrimSpace(opts.DockerImage)
		if img == "" {
			img = "alpine:3.20"
		}
		if err := exec.CommandContext(probeCtx, "docker", "image", "inspect", img).Run(); err != nil {
			return fmt.Errorf("docker sandbox image %q is not present locally", img)
		}
	}

	probeWS, err := os.MkdirTemp("", "akes-sb-probe-*")
	if err != nil {
		return fmt.Errorf("create probe workspace: %w", err)
	}
	defer os.RemoveAll(probeWS)

	sbRes, err := security.WrapCommand(security.SandboxSpec{
		Mode:         string(kind),
		WorkspaceDir: probeWS,
		DataDir:      opts.DataDir,
		ConfigPath:   opts.ConfigPath,
		ExecID:       "probe",
		AllowNetwork: false,
		MaxMemoryMB:  128,
		MaxProcesses: 16,
		DockerImage:  opts.DockerImage,
	}, "/bin/sh", []string{"-c", "echo akes-probe-ok"})
	if err != nil {
		return err
	}
	defer sbRes.Cleanup()

	cmd := exec.CommandContext(probeCtx, sbRes.Binary, sbRes.Args...)
	if sbRes.Kind == security.SandboxSandboxExec || sbRes.Kind == security.SandboxNone {
		cmd.Dir = sbRes.WorkDir
	}
	cmd.Env = sbRes.Env
	oscompat.ConfigureProcessGroupCancel(cmd)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		return fmt.Errorf("probe failed: %v (%s)", runErr, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "akes-probe-ok") {
		return fmt.Errorf("unexpected probe output: %q", strings.TrimSpace(string(out)))
	}
	return nil
}

func resolveToolBinary(candidates ...string) (string, error) {
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if filepath.IsAbs(cand) {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand, nil
			}
			continue
		}
		if p, err := exec.LookPath(cand); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("not found in PATH or standard locations (%s)", strings.Join(candidates, ", "))
}

func probePython(ctx context.Context) RuntimeCapability {
	candidates := []string{"python3", "/usr/bin/python3", "/usr/local/bin/python3", "/opt/homebrew/bin/python3"}
	if runtime.GOOS == "windows" {
		candidates = []string{"python3", "python", "py"}
	}
	bin, err := resolveToolBinary(candidates...)
	if err != nil {
		return RuntimeCapability{Available: false, Error: err.Error()}
	}
	// On macOS, /usr/bin/python3 is an xcrun shim that logs cache warnings inside a strict
	// Seatbelt profile; resolve directly to the underlying CommandLineTools/Xcode binary when possible.
	if runtime.GOOS == "darwin" && bin == "/usr/bin/python3" {
		xCtx, xCancel := context.WithTimeout(ctx, 3*time.Second)
		if xcOut, xErr := exec.CommandContext(xCtx, "xcrun", "--find", "python3").Output(); xErr == nil {
			if resolved := strings.TrimSpace(string(xcOut)); resolved != "" {
				if st, stErr := os.Stat(resolved); stErr == nil && !st.IsDir() {
					bin = resolved
				}
			}
		}
		xCancel()
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, runErr := exec.CommandContext(pCtx, bin, "--version").CombinedOutput()
	if runErr != nil {
		return RuntimeCapability{Available: false, Binary: bin, Error: runErr.Error()}
	}
	return RuntimeCapability{Available: true, Binary: bin, Version: strings.TrimSpace(string(out))}
}

func probeGo(ctx context.Context) RuntimeCapability {
	candidates := []string{"/usr/local/go/bin/go", "/opt/homebrew/bin/go", "/usr/bin/go", "go"}
	if runtime.GOOS == "windows" {
		candidates = []string{"go.exe", "go", `C:\Program Files\Go\bin\go.exe`}
	}
	bin, err := resolveToolBinary(candidates...)
	if err != nil {
		return RuntimeCapability{Available: false, Error: err.Error()}
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pCtx, bin, "version")
	pathPrefix := filepath.Dir(bin) + string(os.PathListSeparator)
	if runtime.GOOS == "windows" {
		cmd.Env = []string{"PATH=" + pathPrefix + os.Getenv("PATH"), "GOTOOLCHAIN=local"}
	} else {
		cmd.Env = []string{"PATH=" + pathPrefix + "/usr/local/bin:/usr/bin:/bin", "GOTOOLCHAIN=local"}
	}
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		return RuntimeCapability{Available: false, Binary: bin, Error: runErr.Error()}
	}
	return RuntimeCapability{Available: true, Binary: bin, Version: strings.TrimSpace(string(out))}
}

func probeBash(ctx context.Context) RuntimeCapability {
	candidates := []string{"bash", "/bin/bash", "/usr/bin/bash", "/opt/homebrew/bin/bash"}
	if runtime.GOOS == "windows" {
		candidates = []string{"bash.exe", "bash", `C:\Program Files\Git\bin\bash.exe`}
	}
	bin, err := resolveToolBinary(candidates...)
	if err != nil {
		return RuntimeCapability{Available: false, Error: err.Error()}
	}
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, runErr := exec.CommandContext(pCtx, bin, "--version").CombinedOutput()
	if runErr != nil {
		return RuntimeCapability{Available: false, Binary: bin, Error: runErr.Error()}
	}
	firstLine := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	return RuntimeCapability{Available: true, Binary: bin, Version: strings.TrimSpace(firstLine)}
}
