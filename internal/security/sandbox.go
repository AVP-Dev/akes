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
	WorkingDir        string // Optional subdirectory inside WorkspaceDir
	DataDir           string
	ConfigPath        string
	ExecID            string
	AllowNetwork      bool
	MaxMemoryMB       int
	MaxProcesses      int
	DockerImage       string
	AllowedEnvVars    []string
	ExtraEnv          map[string]string
	ExtraRWPaths      []string // Optional additional read-write host paths (e.g. isolated per-user Go build cache)
	UserCLIHome       string   // Per-user isolated CLI HOME directory (never shared with host $HOME or other users)
	AllowedHomePaths  []string // Explicit relative subpaths under UserCLIHome (or real $HOME when UserCLIHome is empty)
}

// SandboxResult holds the wrapped command ready for exec.CommandContext.
type SandboxResult struct {
	Kind       SandboxKind
	Binary     string
	Args       []string
	Env        []string
	WorkDir    string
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

// WrapCommand wraps targetBinary + targetArgs inside the resolved sandbox and builds a scrubbed environment
// with an isolated per-execution HOME directory.
func WrapCommand(spec SandboxSpec, targetBinary string, targetArgs []string) (*SandboxResult, error) {
	if spec.WorkspaceDir == "" {
		return nil, errors.New("sandbox workspace directory is required")
	}
	absWorkspace, err := filepath.Abs(spec.WorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace dir: %w", err)
	}
	realWS := resolveRealPath(absWorkspace)

	absWorkDir, relWorkDir, err := resolveSandboxWorkingDir(realWS, spec.WorkingDir)
	if err != nil {
		return nil, err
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
			WorkDir:    absWorkDir,
			Cleanup:    func() {},
			WarningMsg: "running without OS/container sandbox by explicit user permission",
		}, nil
	}

	switch kind {
	case SandboxBwrap:
		sbRoot, err := os.MkdirTemp("", "akes-sb-bwrap-*")
		if err != nil {
			return nil, fmt.Errorf("create bwrap sandbox dir: %w", err)
		}
		sbHome := filepath.Join(sbRoot, "home")
		if err := os.MkdirAll(sbHome, 0o700); err != nil {
			_ = os.RemoveAll(sbRoot)
			return nil, err
		}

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
		// Hide the host user's real $HOME completely, then mount only explicit workspace & adapter auth paths.
		realHome := ""
		if h := os.Getenv("HOME"); h != "" {
			realHome = resolveRealPath(h)
			args = append(args, "--tmpfs", realHome)
		}
		if spec.DataDir != "" {
			if absData, dErr := filepath.Abs(spec.DataDir); dErr == nil {
				args = append(args, "--tmpfs", resolveRealPath(absData))
			}
		}
		if spec.ConfigPath != "" {
			if absCfg, cErr := filepath.Abs(spec.ConfigPath); cErr == nil {
				if _, stErr := os.Stat(absCfg); stErr == nil {
					args = append(args, "--ro-bind", "/dev/null", resolveRealPath(absCfg))
				}
			}
		}
		// Bind isolated per-execution HOME and only explicitly allowed per-user CLI auth subpaths (never host $HOME).
		args = append(args, "--bind", sbHome, sbHome)
		if spec.UserCLIHome != "" {
			authBase := resolveRealPath(spec.UserCLIHome)
			for _, relAuth := range sanitizeHomeSubpaths(spec.AllowedHomePaths) {
				hostAuth := filepath.Join(authBase, relAuth)
				if _, stErr := os.Stat(hostAuth); stErr == nil {
					targetAuth := filepath.Join(sbHome, relAuth)
					if info, _ := os.Stat(hostAuth); info != nil && info.IsDir() {
						_ = os.MkdirAll(targetAuth, 0o700)
					} else {
						_ = os.MkdirAll(filepath.Dir(targetAuth), 0o700)
						_ = os.WriteFile(targetAuth, nil, 0o600)
					}
					args = append(args, "--bind", hostAuth, targetAuth)
				}
			}
		}
		args = append(args, "--bind", realWS, realWS, "--chdir", absWorkDir)
		for _, extra := range spec.ExtraRWPaths {
			if strings.TrimSpace(extra) != "" {
				realExtra := resolveRealPath(extra)
				args = append(args, "--bind", realExtra, realExtra)
			}
		}
		if !spec.AllowNetwork {
			args = append(args, "--unshare-net")
		}
		args = append(args, "--", targetBinary)
		args = append(args, targetArgs...)
		sbEnv := replaceOrAddEnv(env, "HOME", sbHome)
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_CONFIG_HOME", filepath.Join(sbHome, ".config"))
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_DATA_HOME", filepath.Join(sbHome, ".local", "share"))
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_CACHE_HOME", filepath.Join(sbHome, ".cache"))
		return &SandboxResult{
			Kind:    SandboxBwrap,
			Binary:  "bwrap",
			Args:    args,
			Env:     sbEnv,
			WorkDir: absWorkDir,
			Cleanup: func() { _ = os.RemoveAll(sbRoot) },
		}, nil

	case SandboxSandboxExec:
		sbRoot, err := os.MkdirTemp("", "akes-sb-tmp-*")
		if err != nil {
			return nil, fmt.Errorf("create sandbox tmpdir: %w", err)
		}
		sbTmpDir := filepath.Join(sbRoot, "tmp")
		sbHomeDir := filepath.Join(sbRoot, "home")
		if err := os.MkdirAll(sbTmpDir, 0o700); err != nil {
			_ = os.RemoveAll(sbRoot)
			return nil, err
		}
		if err := os.MkdirAll(sbHomeDir, 0o700); err != nil {
			_ = os.RemoveAll(sbRoot)
			return nil, err
		}
		realTmp := resolveRealPath(sbTmpDir)
		realSBHome := resolveRealPath(sbHomeDir)
		allowedAuth := sanitizeHomeSubpaths(spec.AllowedHomePaths)
		var extraRW []string
		for _, extra := range spec.ExtraRWPaths {
			if strings.TrimSpace(extra) != "" {
				extraRW = append(extraRW, resolveRealPath(extra))
			}
		}
		profilePath, err := writeSeatbeltProfile(realWS, realTmp, realSBHome, spec.DataDir, spec.ConfigPath, spec.UserCLIHome, spec.AllowNetwork, allowedAuth, extraRW)
		if err != nil {
			_ = os.RemoveAll(sbRoot)
			return nil, fmt.Errorf("create seatbelt profile: %w", err)
		}
		// Symlink only explicitly allowed per-user CLI auth subpaths into isolated HOME (never host $HOME).
		if spec.UserCLIHome != "" {
			authBase := resolveRealPath(spec.UserCLIHome)
			for _, relAuth := range allowedAuth {
				hostAuth := filepath.Join(authBase, relAuth)
				if _, stErr := os.Stat(hostAuth); stErr == nil {
					linkDest := filepath.Join(realSBHome, relAuth)
					_ = os.MkdirAll(filepath.Dir(linkDest), 0o700)
					_ = os.Symlink(hostAuth, linkDest)
				}
			}
		}
		sbEnv := replaceOrAddEnv(env, "TMPDIR", realTmp)
		sbEnv = replaceOrAddEnv(sbEnv, "HOME", realSBHome)
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_CONFIG_HOME", filepath.Join(realSBHome, ".config"))
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_DATA_HOME", filepath.Join(realSBHome, ".local", "share"))
		sbEnv = replaceOrAddEnv(sbEnv, "XDG_CACHE_HOME", filepath.Join(realSBHome, ".cache"))
		args := []string{"-f", profilePath, targetBinary}
		args = append(args, targetArgs...)
		return &SandboxResult{
			Kind:    SandboxSandboxExec,
			Binary:  "sandbox-exec",
			Args:    args,
			Env:     sbEnv,
			WorkDir: absWorkDir,
			Cleanup: func() {
				_ = os.Remove(profilePath)
				_ = os.RemoveAll(sbRoot)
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
		containerWorkDir := "/workspace"
		if relWorkDir != "" && relWorkDir != "." {
			containerWorkDir = "/workspace/" + relWorkDir
		}
		pidsLimit := 256
		if spec.MaxProcesses > 0 {
			pidsLimit = spec.MaxProcesses
		}
		args := []string{
			"run", "--rm", "-i",
			"--cap-drop=ALL",
			"--security-opt=no-new-privileges",
			fmt.Sprintf("--pids-limit=%d", pidsLimit),
			"-e", "HOME=/tmp",
			"-e", "XDG_CONFIG_HOME=/tmp/.config",
			"-e", "XDG_DATA_HOME=/tmp/.local/share",
			"-e", "XDG_CACHE_HOME=/tmp/.cache",
			"-v", realWS + ":/workspace",
			"-w", containerWorkDir,
		}
		for _, extra := range spec.ExtraRWPaths {
			if strings.TrimSpace(extra) != "" {
				realExtra := resolveRealPath(extra)
				args = append(args, "-v", realExtra+":"+realExtra)
			}
		}
		if spec.UserCLIHome != "" {
			authBase := resolveRealPath(spec.UserCLIHome)
			for _, relAuth := range sanitizeHomeSubpaths(spec.AllowedHomePaths) {
				hostAuth := filepath.Join(authBase, relAuth)
				if _, stErr := os.Stat(hostAuth); stErr == nil {
					args = append(args, "-v", hostAuth+":/tmp/"+relAuth)
				}
			}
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
			Kind:    SandboxDocker,
			Binary:  "docker",
			Args:    args,
			Env:     env,
			WorkDir: absWorkDir,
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

func resolveSandboxWorkingDir(realWS, workingDir string) (absWorkDir, relWorkDir string, err error) {
	wd := strings.TrimSpace(workingDir)
	if wd == "" || wd == "." {
		return realWS, ".", nil
	}
	var joined string
	if filepath.IsAbs(wd) {
		resolvedWD := resolveRealPath(wd)
		rel, rErr := filepath.Rel(realWS, resolvedWD)
		if rErr != nil || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") {
			return "", "", ErrPathTraversal
		}
		joined, err = SafeJoin(realWS, rel)
	} else {
		joined, err = SafeJoin(realWS, wd)
	}
	if err != nil {
		return "", "", err
	}
	realWD := resolveRealPath(joined)
	if !isWithin(realWS, realWD) {
		return "", "", ErrPathTraversal
	}
	rel, err := filepath.Rel(realWS, realWD)
	if err != nil {
		return "", "", ErrPathTraversal
	}
	return realWD, filepath.ToSlash(rel), nil
}

func sanitizeHomeSubpaths(paths []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(p))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func replaceOrAddEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return append(out, prefix+value)
}

func writeSeatbeltProfile(realWS, realTmpDir, realSBHome, dataDir, configPath, userCLIHome string, allowNetwork bool, allowedHomePaths, extraRWPaths []string) (string, error) {
	esc := func(p string) string {
		return strings.ReplaceAll(p, `"`, `\"`)
	}
	netRule := "(deny network*)\n"
	if allowNetwork {
		netRule = "(allow network*)\n"
	}
	var denyRules strings.Builder
	var allowRules strings.Builder
	if home := os.Getenv("HOME"); home != "" {
		realHome := resolveRealPath(home)
		// Deny reading the entire real $HOME by default so arbitrary dotfiles/credentials are inaccessible.
		fmt.Fprintf(&denyRules, "(deny file-read* (subpath \"%s\"))\n", esc(realHome))
		if userCLIHome == "" {
			for _, relAuth := range allowedHomePaths {
				hostAuth := resolveRealPath(filepath.Join(realHome, relAuth))
				if isWithin(realHome, hostAuth) {
					fmt.Fprintf(&allowRules, "(allow file-read* file-write* (subpath \"%s\"))\n", esc(hostAuth))
				}
			}
		}
	}
	if userCLIHome != "" {
		realCLIHome := resolveRealPath(userCLIHome)
		for _, relAuth := range allowedHomePaths {
			hostAuth := resolveRealPath(filepath.Join(realCLIHome, relAuth))
			if isWithin(realCLIHome, hostAuth) {
				fmt.Fprintf(&allowRules, "(allow file-read* file-write* (subpath \"%s\"))\n", esc(hostAuth))
			}
		}
	}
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
	for _, extra := range extraRWPaths {
		fmt.Fprintf(&allowRules, "(allow file-read* file-write* (subpath \"%s\"))\n", esc(extra))
	}
	profile := fmt.Sprintf(`(version 1)
(allow default)
(deny file-write*)
%s(allow file-write*
  (subpath "%s")
  (subpath "%s")
  (subpath "%s")
  (literal "/dev/null"))
%s(allow file-read* file-write* (subpath "%s"))
%s`, denyRules.String(), esc(realWS), esc(realTmpDir), esc(realSBHome), allowRules.String(), esc(realWS), netRule)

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
