package security

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

var ErrSandboxUnavailable = errors.New("no reliable OS or container sandbox available and unisolated execution is disabled")

// ContainerMount maps a host directory to an explicit POSIX path inside a Docker container.
type ContainerMount struct {
	HostPath      string
	ContainerPath string
	ReadOnly      bool
}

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
	ExtraROPaths      []string         // Optional additional read-only host paths (e.g. non-standard GOROOT toolchain)
	ExtraRWPaths      []string         // Optional additional read-write host paths (e.g. isolated per-user Go build cache)
	ContainerMounts   []ContainerMount // Explicit host -> container mount mappings for SandboxDocker
	UserCLIHome       string           // Per-user isolated CLI HOME directory (never shared with host $HOME or other users)
	AllowedHomePaths  []string         // Explicit relative subpaths under UserCLIHome (or real $HOME when UserCLIHome is empty)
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

		realHome := ""
		if h := os.Getenv("HOME"); h != "" {
			realHome = resolveRealPath(h)
		}
		realData := ""
		if spec.DataDir != "" {
			if absData, dErr := filepath.Abs(spec.DataDir); dErr == nil {
				realData = resolveRealPath(absData)
			}
		}
		realCfg := ""
		if spec.ConfigPath != "" {
			if absCfg, cErr := filepath.Abs(spec.ConfigPath); cErr == nil {
				realCfg = resolveRealPath(absCfg)
			}
		}

		args := []string{
			"--die-with-parent",
			"--new-session",
			"--unshare-pid",
			"--unshare-ipc",
			"--cap-drop", "ALL",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--tmpfs", "/var/tmp",
		}
		// Mount only explicit OS binaries/libraries (no broad "--ro-bind / /"),
		// preserving merged-usr root symlinks (/bin -> usr/bin, /lib -> usr/lib, etc.).
		for _, sysRoot := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/libx32"} {
			info, lErr := os.Lstat(sysRoot)
			if lErr != nil {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				if target, rErr := os.Readlink(sysRoot); rErr == nil {
					args = append(args, "--symlink", target, sysRoot)
				}
				continue
			}
			if info.IsDir() {
				args = append(args, "--ro-bind", sysRoot, sysRoot)
			}
		}
		// Bind only minimal non-secret /etc configuration files/dirs needed for dynamic linking, TLS, NSS, and Python.
		etcAllow := []string{
			"/etc/alternatives",
			"/etc/ld.so.cache",
			"/etc/ld.so.conf",
			"/etc/ld.so.conf.d",
			"/etc/ssl",
			"/etc/ca-certificates",
			"/etc/ca-certificates.conf",
			"/etc/pki",
			"/etc/nsswitch.conf",
			"/etc/hosts",
			"/etc/resolv.conf",
			"/etc/localtime",
			"/etc/timezone",
			"/etc/passwd",
			"/etc/group",
			"/etc/os-release",
		}
		if pyEtc, gErr := filepath.Glob("/etc/python*"); gErr == nil {
			etcAllow = append(etcAllow, pyEtc...)
		}
		for _, p := range etcAllow {
			if _, stErr := os.Stat(p); stErr == nil {
				args = append(args, "--ro-bind", p, p)
			}
		}
		// Mount explicitly allowed read-only toolchain paths after filtering out sensitive directories.
		for _, extra := range spec.ExtraROPaths {
			if strings.TrimSpace(extra) == "" {
				continue
			}
			realExtra := resolveRealPath(extra)
			if !isAllowedExtraROPath(realExtra, realData, realCfg, realHome) {
				continue
			}
			if _, stErr := os.Stat(realExtra); stErr == nil {
				args = append(args, "--ro-bind", realExtra, realExtra)
			}
		}
		// If the host target binary lives outside standard OS paths and outside sensitive dirs, bind just that binary.
		if resolvedBin := resolveExecutablePath(targetBinary); resolvedBin != "" {
			if isOutsideStandardOSRoots(resolvedBin) && isAllowedExtraROPath(resolvedBin, realData, realCfg, realHome) {
				if _, stErr := os.Stat(resolvedBin); stErr == nil {
					args = append(args, "--ro-bind", resolvedBin, resolvedBin)
				}
			}
		}
		// Defense-in-depth: hide DataDir/ConfigPath if they ever resided inside an allowlisted prefix.
		if realData != "" && isWithin("/usr", realData) {
			args = append(args, "--tmpfs", realData)
		}
		if realCfg != "" && isWithin("/usr", realCfg) {
			if _, stErr := os.Stat(realCfg); stErr == nil {
				args = append(args, "--ro-bind", "/dev/null", realCfg)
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
			if strings.TrimSpace(extra) == "" {
				continue
			}
			realExtra := resolveRealPath(extra)
			if isSensitiveRoot(realExtra, realData, realCfg, realHome) {
				continue
			}
			args = append(args, "--bind", realExtra, realExtra)
		}
		if !spec.AllowNetwork {
			args = append(args, "--unshare-net")
		}
		args = append(args, "--", targetBinary)
		args = append(args, targetArgs...)
		sbEnv := replaceOrAddEnv(env, "HOME", sbHome)
		sbEnv = replaceOrAddEnv(sbEnv, "TMPDIR", "/tmp")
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
		realHome := ""
		if h := os.Getenv("HOME"); h != "" {
			realHome = resolveRealPath(h)
		}
		realData := ""
		if spec.DataDir != "" {
			if absData, dErr := filepath.Abs(spec.DataDir); dErr == nil {
				realData = resolveRealPath(absData)
			}
		}
		realCfg := ""
		if spec.ConfigPath != "" {
			if absCfg, cErr := filepath.Abs(spec.ConfigPath); cErr == nil {
				realCfg = resolveRealPath(absCfg)
			}
		}
		allowedAuth := sanitizeHomeSubpaths(spec.AllowedHomePaths)
		var extraRW []string
		for _, extra := range spec.ExtraRWPaths {
			if strings.TrimSpace(extra) == "" {
				continue
			}
			realExtra := resolveRealPath(extra)
			if isSensitiveRoot(realExtra, realData, realCfg, realHome) {
				continue
			}
			extraRW = append(extraRW, realExtra)
		}
		var extraRO []string
		for _, extra := range spec.ExtraROPaths {
			if strings.TrimSpace(extra) == "" {
				continue
			}
			realExtra := resolveRealPath(extra)
			if isAllowedExtraROPath(realExtra, realData, realCfg, realHome) {
				extraRO = append(extraRO, realExtra)
			}
		}
		resolvedBin := ""
		if b := resolveExecutablePath(targetBinary); b != "" && isAllowedExtraROPath(b, realData, realCfg, realHome) {
			resolvedBin = b
		}
		profilePath, err := writeSeatbeltProfile(realWS, realTmp, realSBHome, realData, realCfg, realHome, spec.UserCLIHome, spec.AllowNetwork, allowedAuth, extraRW, extraRO, resolvedBin)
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
			containerWorkDir = "/workspace/" + filepath.ToSlash(relWorkDir)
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
			"-e", "TMPDIR=/tmp",
			"-e", "XDG_CONFIG_HOME=/tmp/.config",
			"-e", "XDG_DATA_HOME=/tmp/.local/share",
			"-e", "XDG_CACHE_HOME=/tmp/.cache",
			"-v", realWS + ":/workspace",
			"-w", containerWorkDir,
		}
		if len(spec.ExtraEnv) > 0 {
			envKeys := make([]string, 0, len(spec.ExtraEnv))
			for k := range spec.ExtraEnv {
				if strings.EqualFold(k, "PATH") || strings.EqualFold(k, "HOME") || strings.EqualFold(k, "TMPDIR") {
					continue
				}
				envKeys = append(envKeys, k)
			}
			sort.Strings(envKeys)
			for _, k := range envKeys {
				args = append(args, "-e", k+"="+spec.ExtraEnv[k])
			}
		}
		for _, cm := range spec.ContainerMounts {
			if strings.TrimSpace(cm.HostPath) == "" || strings.TrimSpace(cm.ContainerPath) == "" {
				continue
			}
			cPath := filepath.ToSlash(strings.TrimSpace(cm.ContainerPath))
			if !strings.HasPrefix(cPath, "/") {
				cPath = "/" + cPath
			}
			specArg := resolveRealPath(cm.HostPath) + ":" + cPath
			if cm.ReadOnly {
				specArg += ":ro"
			}
			args = append(args, "-v", specArg)
		}
		for idx, extra := range spec.ExtraRWPaths {
			if strings.TrimSpace(extra) != "" {
				realExtra := resolveRealPath(extra)
				containerExtra := dockerSafeContainerTarget(realExtra, idx)
				args = append(args, "-v", realExtra+":"+containerExtra)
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
			args = append(args, fmt.Sprintf("--memory=%dm", spec.MaxMemoryMB), fmt.Sprintf("--memory-swap=%dm", spec.MaxMemoryMB))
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

func dockerSafeContainerTarget(hostPath string, idx int) string {
	// Never mirror Windows drive-letter or UNC prefixes (e.g. C:\...) as the Linux container target path.
	if vol := filepath.VolumeName(hostPath); vol != "" || !strings.HasPrefix(hostPath, "/") {
		return fmt.Sprintf("/mnt/akes-extra-%d", idx)
	}
	return filepath.ToSlash(hostPath)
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

func writeSeatbeltProfile(realWS, realTmpDir, realSBHome, realData, realCfg, realHome, userCLIHome string, allowNetwork bool, allowedHomePaths, extraRWPaths, extraROPaths []string, resolvedBin string) (string, error) {
	esc := func(p string) string {
		return strings.ReplaceAll(p, `"`, `\"`)
	}
	netRule := "(deny network*)\n"
	if allowNetwork {
		netRule = "(allow network*)\n"
	}
	var denyRules strings.Builder
	var allowRules strings.Builder
	if realHome != "" {
		// Deny reading/writing the host user's real $HOME even if a subpath were otherwise matched.
		fmt.Fprintf(&denyRules, "(deny file-read* file-write* (subpath \"%s\"))\n", esc(realHome))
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
	if realData != "" {
		fmt.Fprintf(&denyRules, "(deny file-read* file-write* (subpath \"%s\"))\n", esc(realData))
	}
	if realCfg != "" {
		fmt.Fprintf(&denyRules, "(deny file-read* file-write* (literal \"%s\"))\n", esc(realCfg))
	}
	for _, extraRO := range extraROPaths {
		fmt.Fprintf(&allowRules, "(allow file-read* (subpath \"%s\"))\n", esc(extraRO))
	}
	if resolvedBin != "" {
		fmt.Fprintf(&allowRules, "(allow file-read* (literal \"%s\"))\n", esc(resolvedBin))
	}
	for _, extra := range extraRWPaths {
		fmt.Fprintf(&allowRules, "(allow file-read* file-write* (subpath \"%s\"))\n", esc(extra))
	}
	// Fail-closed macOS Seatbelt policy: deny everything by default and explicitly allow lightweight
	// OS libraries, toolchains, and authorized workspace/cache/temp subpaths.
	// Note: ordering places explicit deny rules for $HOME, DataDir, and ConfigPath before
	// more specific subpath allow rules (realWS, extraRWPaths, allowedHomePaths).
	// `(literal "/")` is required by macOS dyld initialization and only permits `/` itself, not any subdirectories.
	profile := fmt.Sprintf(`(version 1)
(deny default)
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow sysctl-read)
(allow mach-lookup)
(allow ipc-posix-shm*)
(allow file-read-metadata)
(allow file-ioctl
  (literal "/dev/null")
  (literal "/dev/zero")
  (literal "/dev/random")
  (literal "/dev/urandom")
  (literal "/dev/dtracehelper"))
(allow file-read*
  (literal "/")
  (subpath "/System")
  (subpath "/usr")
  (subpath "/bin")
  (subpath "/sbin")
  (subpath "/dev")
  (subpath "/etc")
  (subpath "/private/etc")
  (subpath "/Library/Apple")
  (subpath "/Library/Developer/CommandLineTools")
  (subpath "/Library/Frameworks")
  (subpath "/Applications/Xcode.app/Contents/Developer")
  (subpath "/opt/homebrew")
  (subpath "/private/var/db/timezone")
  (subpath "/private/var/select"))
%s(allow file-read* file-write*
  (subpath "%s")
  (subpath "%s")
  (subpath "%s"))
(allow file-write*
  (literal "/dev/null")
  (literal "/dev/zero")
  (literal "/dev/dtracehelper"))
%s%s`, denyRules.String(), esc(realWS), esc(realTmpDir), esc(realSBHome), allowRules.String(), netRule)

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

func resolveExecutablePath(binary string) string {
	trimmed := strings.TrimSpace(binary)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) {
		lookedUp, err := exec.LookPath(trimmed)
		if err != nil {
			return ""
		}
		trimmed = lookedUp
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return ""
	}
	return resolveRealPath(abs)
}

func isOutsideStandardOSRoots(p string) bool {
	for _, root := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32"} {
		if p == root || isWithin(root, p) {
			return false
		}
	}
	return true
}

func isSensitiveRoot(p, realData, realCfg, realHome string) bool {
	switch p {
	case "", "/", "/home", "/Users", "/root", "/etc", "/private/etc",
		"/tmp", "/private/tmp", "/var", "/private/var", "/var/tmp", "/private/var/tmp":
		return true
	}
	if realData != "" && (p == realData || isWithin(p, realData)) {
		return true
	}
	if realCfg != "" && (p == realCfg || isWithin(p, realCfg)) {
		return true
	}
	if realHome != "" && (p == realHome || isWithin(p, realHome)) {
		return true
	}
	return false
}

func isVerifiedGoToolchainDir(p string) bool {
	if p == "" {
		return false
	}
	fmtDir, err := os.Stat(filepath.Join(p, "src", "fmt"))
	if err != nil || !fmtDir.IsDir() {
		return false
	}
	for _, name := range []string{"go", "go.exe"} {
		if info, err := os.Stat(filepath.Join(p, "bin", name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func isAllowedExtraROPath(p, realData, realCfg, realHome string) bool {
	if isSensitiveRoot(p, realData, realCfg, realHome) {
		return false
	}
	if realData != "" && isWithin(realData, p) {
		return false
	}
	if realHome != "" && isWithin(realHome, p) {
		// Allow a verified read-only Go toolchain directory (e.g. GitHub hostedtoolcache, mise, asdf)
		// without permitting arbitrary paths inside the host user's home directory.
		return isVerifiedGoToolchainDir(p)
	}
	return true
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
