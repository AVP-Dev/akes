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
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--bind", absWorkspace, absWorkspace,
			"--chdir", absWorkspace,
		}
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
		profilePath, err := writeSeatbeltProfile(absWorkspace, spec.AllowNetwork)
		if err != nil {
			return nil, fmt.Errorf("create seatbelt profile: %w", err)
		}
		args := []string{"-f", profilePath, targetBinary}
		args = append(args, targetArgs...)
		return &SandboxResult{
			Kind:   SandboxSandboxExec,
			Binary: "sandbox-exec",
			Args:   args,
			Env:    env,
			Cleanup: func() {
				_ = os.Remove(profilePath)
			},
		}, nil

	case SandboxDocker:
		image := spec.DockerImage
		if image == "" {
			image = "alpine:3.20"
		}
		args := []string{
			"run", "--rm", "-i",
			"--cap-drop=ALL",
			"--security-opt=no-new-privileges",
			"-v", absWorkspace + ":/workspace",
			"-w", "/workspace",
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
			Kind:    SandboxDocker,
			Binary:  "docker",
			Args:    args,
			Env:     env,
			Cleanup: func() {},
		}, nil

	default:
		return nil, ErrSandboxUnavailable
	}
}

func writeSeatbeltProfile(absWorkspace string, allowNetwork bool) (string, error) {
	escaped := strings.ReplaceAll(absWorkspace, `"`, `\"`)
	netRule := "(deny network*)\n"
	if allowNetwork {
		netRule = "(allow network*)\n"
	}
	profile := fmt.Sprintf(`(version 1)
(allow default)
(deny file-write*)
(allow file-write*
  (subpath "%s")
  (subpath "/tmp")
  (subpath "/private/tmp")
  (subpath "/private/var/folders")
  (literal "/dev/null"))
%s`, escaped, netRule)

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

// BuildCleanEnv creates an allowlisted environment slice without leaking AKES secrets.
func BuildCleanEnv(allowed []string, extra map[string]string) []string {
	if len(allowed) == 0 {
		allowed = []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM", "TMPDIR"}
	}
	var env []string
	seen := make(map[string]bool)
	for _, k := range allowed {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		if val, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+val)
			seen[k] = true
		}
	}
	for k, v := range extra {
		if k == "" {
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}
