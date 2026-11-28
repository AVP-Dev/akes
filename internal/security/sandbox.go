package security

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var ErrSandboxUnavailable = errors.New("no reliable OS or container sandbox available and unisolated execution is disabled")

// SandboxKind identifies the isolation mechanism used for a subprocess.
type SandboxKind string

const (
	SandboxBwrap       SandboxKind = "bwrap"
	SandboxSandboxExec SandboxKind = "sandbox-exec"
	SandboxDocker      SandboxKind = "docker"
	SandboxNone        SandboxKind = "none"
)

// SandboxSpec describes isolation constraints for a CLI agent invocation.
type SandboxSpec struct {
	Mode              string // "auto", "bwrap", "sandbox-exec", "docker", "none"
	AllowUnisolated   bool
	ExplicitTaskAllow bool
	WorkspaceDir      string
	DataDir           string
	ConfigPath        string
	ExecID            string
	AllowNetwork      bool
	MaxMemoryMB       int
	DockerImage       string
	AllowedEnvVars    []string
	ExtraEnv          map[string]string
}

// SandboxResult holds the wrapped command ready for exec.CommandContext.
type SandboxResult struct {
	Kind       SandboxKind
	Binary     string
	Args       []string
	Env        []string
	Cleanup    func()
	WarningMsg string
}

// DetectSandbox selects the active sandbox kind based on requested mode and host OS binaries.
func DetectSandbox(mode string) SandboxKind {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	switch mode {
	case "bwrap":
		if _, err := exec.LookPath("bwrap"); err == nil {
			return SandboxBwrap
		}
		return ""
	case "sandbox-exec":
		if runtime.GOOS == "darwin" {
			if _, err := exec.LookPath("sandbox-exec"); err == nil {
				return SandboxSandboxExec
			}
		}
		return ""
	case "docker":
		if _, err := exec.LookPath("docker"); err == nil {
			return SandboxDocker
		}
		return ""
	case "none":
		return SandboxNone
	case "auto":
		if runtime.GOOS == "linux" {
			if _, err := exec.LookPath("bwrap"); err == nil {
				return SandboxBwrap
			}
		}
		if runtime.GOOS == "darwin" {
			if _, err := exec.LookPath("sandbox-exec"); err == nil {
				return SandboxSandboxExec
			}
		}
		if _, err := exec.LookPath("docker"); err == nil {
			return SandboxDocker
		}
		return ""
	default:
		return ""
	}
}

// WrapCommand wraps targetBinary + targetArgs inside the resolved sandbox and builds a scrubbed environment.
func WrapCommand(spec SandboxSpec, targetBinary string, targetArgs []string) (*SandboxResult, error) {
	if spec.WorkspaceDir == "" {
		return nil, errors.New("sandbox workspace directory is required")
	}
	absWorkspace, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace dir: %w", err)
	}
	env := BuildCleanEnv(spec.AllowedEnvVars, spec.ExtraEnv)

	kind := DetectSandbox(spec.Mode)
	if kind == "" || kind == SandboxNone {
		if !spec.AllowUnisolated || !spec.ExplicitTaskAllow {
			return nil, ErrSandboxUnavailable
		}
		return &SandboxResult{
			Kind:       SandboxNone,
			Binary:     targetBinary,
			Args:       append([]string(nil), targetArgs...),
			Env:        env,
			Cleanup:    func() {},
			WarningMsg: "running without OS/container sandbox by explicit user permission",
		}, nil
	}

	switch kind {
	case SandboxBwrap:
		args := []string{
			"--die-with-parent",
			"--new-session",
			"--unshare-pid",
			"--unshare-ipc",
			"--cap-drop", "ALL",
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
		}
		// Hide AKES runtime data (akes.db, attachments, repositories, logs, backups) and config secrets,
		// then bind only the approved workspace directory read-write.
		if spec.DataDir != "" {
			if absData, dErr := filepath.Abs(spec.DataDir); dErr == nil {
				args = append(args, "--tmpfs", absData)
			}
		}
		if spec.ConfigPath != "" {
			if absCfg, cErr := filepath.Abs(spec.ConfigPath); cErr == nil {
				if _, stErr := os.Stat(absCfg); stErr == nil {
					args = append(args, "--ro-bind", "/dev/null", absCfg)
				}
			}
		}
		if home := os.Getenv("HOME"); home != "" {
			for _, sub := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".netrc", ".git-credentials", ".config/gh"} {
				p := filepath.Join(home, sub)
				if info, stErr := os.Stat(p); stErr == nil {
					if info.IsDir() {
						args = append(args, "--tmpfs", p)
					} else {
						args = append(args, "--ro-bind", "/dev/null", p)
					}
				}
			}
		}
		args = append(args, "--bind", absWorkspace, absWorkspace, "--chdir", absWorkspace)
		if !spec.AllowNetwork {
			args = append(args, "--unshare-net")
		}
		args = append(args, "--", targetBinary)
		args = append(args, targetArgs...)
		return &SandboxResult{
			Kind:    SandboxBwrap,
			Binary:  "bwrap",
			Args:    args,
			Env:     env,
			Cleanup: func() {},
		}, nil

	case SandboxSandboxExec:
		sbTmpDir, err := os.MkdirTemp("", "akes-sb-tmp-*")
		if err != nil {
			return nil, fmt.Errorf("create sandbox tmpdir: %w", err)
		}
		realTmp := resolveRealPath(sbTmpDir)
		profilePath, err := writeSeatbeltProfile(absWorkspace, realTmp, spec.DataDir, spec.ConfigPath, spec.AllowNetwork)
		if err != nil {
			_ = os.RemoveAll(sbTmpDir)
			return nil, fmt.Errorf("create seatbelt profile: %w", err)
		}
		// Override TMPDIR to the isolated per-execution temp directory so other /var/folders paths stay protected.
		sbEnv := make([]string, 0, len(env)+1)
		for _, kv := range env {
			if !strings.HasPrefix(kv, "TMPDIR=") {
				sbEnv = append(sbEnv, kv)
			}
		}
		sbEnv = append(sbEnv, "TMPDIR="+realTmp)
		args := []string{"-f", profilePath, targetBinary}
		args = append(args, targetArgs...)
		return &SandboxResult{
			Kind:   SandboxSandboxExec,
			Binary: "sandbox-exec",
			Args:   args,
			Env:    sbEnv,
			Cleanup: func() {
				_ = os.Remove(profilePath)
				_ = os.RemoveAll(sbTmpDir)
			},
		}, nil

	case SandboxDocker:
		image := spec.DockerImage
		if image == "" {
			image = "alpine:3.20"
		}
		containerName := ""
		if spec.ExecID != "" {
			containerName = "akes-sb-" + strings.ReplaceAll(spec.ExecID, "_", "-")
		}
		args := []string{
			"run", "--rm", "-i",
			"--cap-drop=ALL",
			"--security-opt=no-new-privileges",
			"--pids-limit=256",
			"-v", absWorkspace + ":/workspace",
			"-w", "/workspace",
		}
		if containerName != "" {
			args = append(args, "--name", containerName)
		}
		if !spec.AllowNetwork {
			args = append(args, "--network=none")
		}
		if spec.MaxMemoryMB > 0 {
			args = append(args, fmt.Sprintf("--memory=%dm", spec.MaxMemoryMB))
		}
		args = append(args, image, targetBinary)
		args = append(args, targetArgs...)
		return &SandboxResult{
			Kind:   SandboxDocker,
			Binary: "docker",
			Args:   args,
			Env:    env,
			Cleanup: func() {
				if containerName != "" {
					_ = exec.Command("docker", "rm", "-f", containerName).Run()
				}
			},
		}, nil

	default:
		return nil, ErrSandboxUnavailable
	}
}

func resolveRealPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func writeSeatbeltProfile(absWorkspace, realTmpDir, dataDir, configPath string, allowNetwork bool) (string, error) {
	esc := func(p string) string {
		return strings.ReplaceAll(p, `"`, `\"`)
	}
	realWS := resolveRealPath(absWorkspace)
	netRule := "(deny network*)\n"
	if allowNetwork {
		netRule = "(allow network*)\n"
	}
	var denyRules strings.Builder
	if dataDir != "" {
		realData := resolveRealPath(dataDir)
		fmt.Fprintf(&denyRules, "(deny file-read* (subpath \"%s\"))\n", esc(realData))
		fmt.Fprintf(&denyRules, "(deny file-write* (subpath \"%s\"))\n", esc(realData))
	}
	if configPath != "" {
		realCfg := resolveRealPath(configPath)
		fmt.Fprintf(&denyRules, "(deny file-read* (literal \"%s\"))\n", esc(realCfg))
		fmt.Fprintf(&denyRules, "(deny file-write* (literal \"%s\"))\n", esc(realCfg))
	}
	if home := os.Getenv("HOME"); home != "" {
		realHome := resolveRealPath(home)
		for _, sub := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".netrc", ".git-credentials", ".config/gh"} {
			fmt.Fprintf(&denyRules, "(deny file-read* (subpath \"%s\"))\n", esc(filepath.Join(realHome, sub)))
		}
	}
	profile := fmt.Sprintf(`(version 1)
(allow default)
(deny file-write*)
(allow file-write*
  (subpath "%s")
  (subpath "%s")
  (literal "/dev/null"))
%s(allow file-read* file-write* (subpath "%s"))
%s`, esc(realWS), esc(realTmpDir), denyRules.String(), esc(realWS), netRule)

	f, err := os.CreateTemp("", "akes-seatbelt-*.sb")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.WriteString(profile); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

var dangerousEnvVars = map[string]bool{
	"LD_PRELOAD":            true,
	"LD_LIBRARY_PATH":       true,
	"DYLD_INSERT_LIBRARIES": true,
	"DYLD_LIBRARY_PATH":     true,
	"PYTHONPATH":            true,
	"NODE_OPTIONS":          true,
	"BASH_ENV":              true,
	"ENV":                   true,
	"PERL5OPT":              true,
	"RUBYOPT":               true,
	"GOFLAGS":               true,
}

// BuildCleanEnv creates an allowlisted environment slice without leaking AKES secrets or dangerous loader overrides.
func BuildCleanEnv(allowed []string, extra map[string]string) []string {
	if len(allowed) == 0 {
		allowed = []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM", "TMPDIR"}
	}
	var env []string
	seen := make(map[string]bool)
	for _, k := range allowed {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] || dangerousEnvVars[strings.ToUpper(k)] {
			continue
		}
		if val, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+val)
			seen[k] = true
		}
	}
	for k, v := range extra {
		if k == "" || dangerousEnvVars[strings.ToUpper(k)] {
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}
