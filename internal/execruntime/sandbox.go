package execruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

// SandboxRunnerConfig configures the isolated SandboxRunner.
type SandboxRunnerConfig struct {
	Enabled           bool
	SandboxRequired   bool
	SandboxBackend    string // "auto", "bwrap", "sandbox-exec", "docker", "none"
	AllowUnisolated   bool
	NetworkAccess     bool
	DockerImage       string
	DefaultTimeoutSec int
	MaxTimeoutSec     int
	MaxMemoryMB       int
	MaxProcesses      int
	MaxOutputBytes    int
	MaxWorkspaceBytes int64
	DataDir           string
	ConfigPath        string
	GoCacheRoot       string
	Redactor          *security.Redactor
}

// SandboxRunner executes Python, Go, and Bash programs inside an OS/container sandbox.
type SandboxRunner struct {
	cfg      SandboxRunnerConfig
	redactor *security.Redactor
}

// NewSandboxRunner constructs a SandboxRunner.
func NewSandboxRunner(cfg SandboxRunnerConfig) *SandboxRunner {
	if cfg.DefaultTimeoutSec <= 0 {
		cfg.DefaultTimeoutSec = 30
	}
	if cfg.MaxTimeoutSec <= 0 {
		cfg.MaxTimeoutSec = 300
	}
	if cfg.MaxMemoryMB <= 0 {
		cfg.MaxMemoryMB = 512
	}
	if cfg.MaxProcesses <= 0 {
		cfg.MaxProcesses = 32
	}
	if cfg.MaxOutputBytes <= 0 {
		cfg.MaxOutputBytes = 1024 * 1024
	}
	if cfg.MaxWorkspaceBytes <= 0 {
		cfg.MaxWorkspaceBytes = 100 * 1024 * 1024
	}
	red := cfg.Redactor
	if red == nil {
		red = security.NewRedactor()
	}
	return &SandboxRunner{cfg: cfg, redactor: red}
}

// ProbeCapabilities inspects and verifies host sandbox and runtime capabilities.
func (r *SandboxRunner) ProbeCapabilities(ctx context.Context) CapabilityReport {
	return ProbeCapabilities(ctx, ProbeOptions{
		Enabled:         r.cfg.Enabled,
		SandboxRequired: r.cfg.SandboxRequired,
		SandboxBackend:  r.cfg.SandboxBackend,
		AllowUnisolated: r.cfg.AllowUnisolated,
		NetworkAccess:   r.cfg.NetworkAccess,
		DockerImage:     r.cfg.DockerImage,
		DataDir:         r.cfg.DataDir,
		ConfigPath:      r.cfg.ConfigPath,
	})
}

type runOutcome struct {
	Status         ExecutionStatus
	ExitCode       int
	Stdout         string
	Stderr         string
	StdoutBytes    int
	StderrBytes    int
	Truncated      bool
	DurationMS     int64
	SandboxBackend string
	Error          string
}

// Run executes code or script_path in ws under OS/container isolation and resource limits.
func (r *SandboxRunner) Run(ctx context.Context, ws Workspace, execID string, req ExecuteRequest, onOutput func(string)) runOutcome {
	started := time.Now()
	if !r.cfg.Enabled {
		return runOutcome{Status: ExecBlocked, ExitCode: -1, Error: ErrDisabled.Error()}
	}

	switch req.Language {
	case LangPython, LangGo, LangBash:
	default:
		return runOutcome{Status: ExecFailed, ExitCode: -1, Error: fmt.Sprintf("%v: %q", ErrUnsupportedLanguage, req.Language)}
	}

	hasCode := strings.TrimSpace(req.Code) != ""
	hasScript := strings.TrimSpace(req.ScriptPath) != ""
	if !hasCode && !hasScript {
		return runOutcome{Status: ExecFailed, ExitCode: -1, Error: "either code or script_path is required"}
	}
	if hasCode && hasScript {
		return runOutcome{Status: ExecFailed, ExitCode: -1, Error: "provide either code or script_path, not both"}
	}

	caps := r.ProbeCapabilities(ctx)
	if !caps.ExecutionAvailable {
		msg := caps.SandboxError
		if msg == "" {
			msg = ErrSandboxBlocked.Error()
		}
		return runOutcome{Status: ExecBlocked, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: msg}
	}
	langCap := caps.Languages[req.Language]
	if !langCap.Available || langCap.Binary == "" {
		return runOutcome{
			Status:         ExecFailed,
			ExitCode:       -1,
			SandboxBackend: caps.SandboxBackend,
			Error:          fmt.Sprintf("%v (%s): %s", ErrRuntimeUnavailable, req.Language, langCap.Error),
		}
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = r.cfg.DefaultTimeoutSec
	}
	if timeoutSec > r.cfg.MaxTimeoutSec {
		timeoutSec = r.cfg.MaxTimeoutSec
	}

	// Materialize temporary entrypoint script if inline code was passed, or validate existing script_path.
	var tempFiles []string
	cleanupTemp := func() {
		root, err := security.OpenRootNoFollow(ws.RootPath)
		if err != nil {
			return
		}
		defer root.Close()
		for _, rel := range tempFiles {
			_ = root.Remove(rel)
		}
	}
	defer cleanupTemp()

	var scriptRel string
	if hasCode {
		ext := ".sh"
		switch req.Language {
		case LangPython:
			ext = ".py"
		case LangGo:
			ext = ".go"
		}
		scriptRel = "akes_exec_" + execID + ext
		root, err := security.OpenRootNoFollow(ws.RootPath)
		if err != nil {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: err.Error()}
		}
		f, oErr := root.OpenFile(scriptRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if oErr != nil {
			_ = root.Close()
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: oErr.Error()}
		}
		_, wErr := f.WriteString(req.Code)
		cErr := f.Close()
		_ = root.Close()
		if wErr != nil || cErr != nil {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: "failed to write temporary script"}
		}
		tempFiles = append(tempFiles, scriptRel)
	} else {
		cleanRel, err := security.ValidateWorkspaceRelPath(ws.RootPath, req.ScriptPath, security.WorkspacePathOptions{ReservedPrefixes: []string{"akes_exec_", ".akes_exec_"}})
		if err != nil {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: err.Error()}
		}
		root, err := security.OpenRootNoFollow(ws.RootPath)
		if err != nil {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: err.Error()}
		}
		info, stErr := root.Lstat(cleanRel)
		_ = root.Close()
		if stErr != nil {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: stErr.Error()}
		}
		if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: "script_path must be a regular file inside the workspace"}
		}
		scriptRel = filepath.ToSlash(cleanRel)
	}

	if storage.DirSize(ws.RootPath) > r.cfg.MaxWorkspaceBytes {
		return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: ErrWorkspaceSizeLimit.Error()}
	}

	var extraRW []string
	var extraRO []string
	var containerMounts []security.ContainerMount
	// Set GOMEMLIMIT to 80% of MaxMemoryMB as a cooperative Go runtime GC soft target;
	// hard enforcement comes from cgroups/Docker and the host-side RSS watchdog below.
	goMemSoftMB := r.cfg.MaxMemoryMB
	if goMemSoftMB > 16 {
		goMemSoftMB = (goMemSoftMB * 4) / 5
	}
	extraEnv := map[string]string{
		"LANG":                    "C.UTF-8",
		"LC_ALL":                  "C.UTF-8",
		"TERM":                    "dumb",
		"PYTHONDONTWRITEBYTECODE": "1",
		"PYTHONNOUSERSITE":        "1",
		"PYTHONUNBUFFERED":        "1",
		"CGO_ENABLED":             "0",
		"GOMEMLIMIT":              fmt.Sprintf("%dMiB", goMemSoftMB),
	}
	if !r.cfg.NetworkAccess {
		extraEnv["GOPROXY"] = "off"
		extraEnv["GOSUMDB"] = "off"
	}

	// Construct explicit minimal PATH containing system dirs + detected language binary dir.
	if caps.SandboxBackend == string(security.SandboxDocker) {
		extraEnv["PATH"] = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	} else {
		var pathDirs []string
		if runtime.GOOS == "windows" {
			if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
				pathDirs = append(pathDirs, filepath.Join(sysRoot, "System32"), sysRoot)
			}
		} else {
			pathDirs = []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
		}
		if dir := filepath.Dir(langCap.Binary); dir != "" && dir != "." {
			pathDirs = append([]string{dir}, pathDirs...)
		}
		extraEnv["PATH"] = dedupJoinPath(pathDirs)
	}

	if req.Language == LangGo {
		extraEnv["GOTOOLCHAIN"] = "local"
		extraEnv["GOMAXPROCS"] = "2"
		if caps.SandboxBackend != string(security.SandboxDocker) {
			grCmd := exec.CommandContext(ctx, langCap.Binary, "env", "GOROOT")
			grCmd.Env = []string{"PATH=" + extraEnv["PATH"], "GOTOOLCHAIN=local"}
			if grOut, grErr := grCmd.Output(); grErr == nil {
				if gr := strings.TrimSpace(string(grOut)); gr != "" {
					extraEnv["GOROOT"] = gr
					extraRO = append(extraRO, gr)
				}
			}
		}
		if r.cfg.GoCacheRoot != "" {
			userCache := filepath.Join(r.cfg.GoCacheRoot, sanitizePathSegment(ws.UserID))
			if mkErr := os.MkdirAll(userCache, 0o750); mkErr == nil {
				_ = os.MkdirAll(filepath.Join(userCache, "gopath"), 0o750)
				if caps.SandboxBackend == string(security.SandboxDocker) {
					containerMounts = append(containerMounts, security.ContainerMount{
						HostPath:      userCache,
						ContainerPath: "/gocache",
					})
					extraEnv["GOCACHE"] = "/gocache"
					extraEnv["GOPATH"] = "/gocache/gopath"
				} else {
					extraRW = append(extraRW, userCache)
					extraEnv["GOCACHE"] = userCache
					extraEnv["GOPATH"] = filepath.Join(userCache, "gopath")
				}
			}
		}
	}

	targetBinary, targetArgs := r.buildInvocation(caps.SandboxBackend, req.Language, langCap.Binary, scriptRel, execID, req.Arguments, timeoutSec, &tempFiles)

	allowUnisolated := !r.cfg.SandboxRequired && r.cfg.AllowUnisolated && caps.SandboxBackend == string(security.SandboxNone)
	sbSpec := security.SandboxSpec{
		Mode:              caps.SandboxBackend,
		AllowUnisolated:   allowUnisolated,
		ExplicitTaskAllow: allowUnisolated,
		WorkspaceDir:      ws.RootPath,
		DataDir:           r.cfg.DataDir,
		ConfigPath:        r.cfg.ConfigPath,
		ExecID:            execID,
		AllowNetwork:      r.cfg.NetworkAccess,
		MaxMemoryMB:       r.cfg.MaxMemoryMB,
		MaxProcesses:      r.cfg.MaxProcesses,
		DockerImage:       r.cfg.DockerImage,
		AllowedEnvVars:    []string{}, // never inherit arbitrary host env vars or secrets
		ExtraEnv:          extraEnv,
		ExtraROPaths:      extraRO,
		ExtraRWPaths:      extraRW,
		ContainerMounts:   containerMounts,
	}

	sbRes, err := security.WrapCommand(sbSpec, targetBinary, targetArgs)
	if err != nil {
		return runOutcome{Status: ExecBlocked, ExitCode: -1, SandboxBackend: caps.SandboxBackend, Error: err.Error()}
	}
	defer sbRes.Cleanup()

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	launchBin, launchArgs := wrapWithLinuxCgroup(caps.CgroupBackend, sbRes.Binary, sbRes.Args, r.cfg.MaxMemoryMB, r.cfg.MaxProcesses)
	cmd := exec.CommandContext(execCtx, launchBin, launchArgs...)
	if sbRes.Kind == security.SandboxSandboxExec || sbRes.Kind == security.SandboxNone {
		cmd.Dir = sbRes.WorkDir
	}
	cmd.Env = systemdUserSessionEnv(sbRes.Env, launchBin)
	oscompat.ConfigureProcessGroupCancel(cmd)

	stdoutPipe, sErr := cmd.StdoutPipe()
	stderrPipe, eErr := cmd.StderrPipe()
	if sErr != nil || eErr != nil {
		return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: string(sbRes.Kind), Error: "failed to capture process pipes"}
	}

	if err := cmd.Start(); err != nil {
		return runOutcome{Status: ExecFailed, ExitCode: -1, SandboxBackend: string(sbRes.Kind), Error: r.redactor.Redact(err.Error())}
	}

	// Watch context cancellation/timeout, workspace size, and descendant RSS/process count
	// so resource limits are actively enforced even on platforms without cgroups (e.g. macOS).
	watchDone := make(chan struct{})
	var limitMu sync.Mutex
	var limitReason string
	maxMemBytes := int64(r.cfg.MaxMemoryMB) * 1024 * 1024
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-execCtx.Done():
				killProcessTree(cmd)
				return
			case <-watchDone:
				return
			case <-ticker.C:
				if r.cfg.MaxWorkspaceBytes > 0 && storage.DirSize(ws.RootPath) > r.cfg.MaxWorkspaceBytes {
					limitMu.Lock()
					limitReason = ErrWorkspaceSizeLimit.Error()
					limitMu.Unlock()
					killProcessTree(cmd)
					return
				}
				if (maxMemBytes > 0 || r.cfg.MaxProcesses > 0) && cmd.Process != nil && cmd.Process.Pid > 0 {
					procs, rss := measureProcessTree(cmd.Process.Pid)
					if maxMemBytes > 0 && rss > maxMemBytes {
						limitMu.Lock()
						limitReason = fmt.Sprintf("%s (%d MiB limit)", ErrMemoryLimit.Error(), r.cfg.MaxMemoryMB)
						limitMu.Unlock()
						killProcessTree(cmd)
						return
					}
					if r.cfg.MaxProcesses > 0 && procs > r.cfg.MaxProcesses {
						limitMu.Lock()
						limitReason = fmt.Sprintf("%s (%d processes limit)", ErrProcessLimit.Error(), r.cfg.MaxProcesses)
						limitMu.Unlock()
						killProcessTree(cmd)
						return
					}
				}
			}
		}
	}()

	stdoutBuf := newCappedBuffer(r.cfg.MaxOutputBytes, r.redactor, onOutput)
	stderrBuf := newCappedBuffer(r.cfg.MaxOutputBytes, r.redactor, onOutput)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stdoutBuf, stdoutPipe)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stderrBuf, stderrPipe)
	}()

	wg.Wait()
	waitErr := cmd.Wait()
	close(watchDone)

	durMS := time.Since(started).Milliseconds()
	outStr, outTotal, outTrunc := stdoutBuf.Snapshot()
	errStr, errTotal, errTrunc := stderrBuf.Snapshot()

	limitMu.Lock()
	exceededReason := limitReason
	limitMu.Unlock()

	outcome := runOutcome{
		ExitCode:       0,
		Stdout:         outStr,
		Stderr:         errStr,
		StdoutBytes:    outTotal,
		StderrBytes:    errTotal,
		Truncated:      outTrunc || errTrunc,
		DurationMS:     durMS,
		SandboxBackend: string(sbRes.Kind),
	}

	switch {
	case exceededReason != "":
		outcome.Status = ExecFailed
		outcome.ExitCode = -1
		outcome.Error = exceededReason
	case errors.Is(execCtx.Err(), context.DeadlineExceeded):
		outcome.Status = ExecTimedOut
		outcome.ExitCode = -1
		outcome.Error = fmt.Sprintf("execution timed out after %ds", timeoutSec)
	case errors.Is(execCtx.Err(), context.Canceled):
		outcome.Status = ExecCancelled
		outcome.ExitCode = -1
		outcome.Error = "execution cancelled"
	case waitErr != nil:
		outcome.Status = ExecFailed
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			outcome.ExitCode = ee.ExitCode()
		} else {
			outcome.ExitCode = -1
		}
		outcome.Error = r.redactor.Redact(waitErr.Error())
	default:
		outcome.Status = ExecCompleted
		outcome.ExitCode = 0
	}
	return outcome
}

func (r *SandboxRunner) buildInvocation(backend string, lang Language, binPath, scriptRel, execID string, userArgs []string, timeoutSec int, tempFiles *[]string) (string, []string) {
	// Inside Docker, tools are invoked by binary name inside the Linux container image.
	effectiveBin := binPath
	if backend == string(security.SandboxDocker) {
		switch lang {
		case LangPython:
			effectiveBin = "python3"
		case LangGo:
			effectiveBin = "go"
		case LangBash:
			effectiveBin = "bash"
		}
	}

	// Native Windows processes (outside Docker) cannot invoke /bin/sh or POSIX ulimit.
	if runtime.GOOS == "windows" && backend != string(security.SandboxDocker) {
		switch lang {
		case LangPython:
			return effectiveBin, append([]string{scriptRel}, userArgs...)
		case LangBash:
			return effectiveBin, append([]string{"--noprofile", "--norc", scriptRel}, userArgs...)
		case LangGo:
			return effectiveBin, append([]string{"run", "./" + scriptRel}, userArgs...)
		default:
			return effectiveBin, append([]string{scriptRel}, userArgs...)
		}
	}

	cpuSec := timeoutSec + 5
	fsizeBlocks := r.cfg.MaxWorkspaceBytes / 512
	if fsizeBlocks < 2048 {
		fsizeBlocks = 2048
	}
	var limitParts []string
	limitParts = append(limitParts, fmt.Sprintf("ulimit -t %d 2>/dev/null || true", cpuSec))
	limitParts = append(limitParts, fmt.Sprintf("ulimit -f %d 2>/dev/null || true", fsizeBlocks))
	if runtime.GOOS == "linux" && lang != LangGo && r.cfg.MaxMemoryMB > 0 && backend != string(security.SandboxDocker) {
		kb := r.cfg.MaxMemoryMB * 1024
		limitParts = append(limitParts, fmt.Sprintf("ulimit -v %d 2>/dev/null || true", kb))
	}
	limitPreamble := strings.Join(limitParts, "; ")

	switch lang {
	case LangGo:
		binRel := "akes_exec_" + execID + ".bin"
		*tempFiles = append(*tempFiles, binRel)
		// Build inside sandbox then execute the compiled binary with user arguments.
		shellScript := limitPreamble + `; ` + shellQuote(effectiveBin) + ` build -o ` + shellQuote("./"+binRel) + ` ` + shellQuote("./"+scriptRel) + ` && exec ` + shellQuote("./"+binRel) + ` "$@"`
		args := append([]string{"-c", shellScript, "akes-go"}, userArgs...)
		return "/bin/sh", args
	case LangPython:
		shellScript := limitPreamble + `; exec ` + shellQuote(effectiveBin) + ` ` + shellQuote(scriptRel) + ` "$@"`
		args := append([]string{"-c", shellScript, "akes-python"}, userArgs...)
		return "/bin/sh", args
	case LangBash:
		shellScript := limitPreamble + `; exec ` + shellQuote(effectiveBin) + ` --noprofile --norc ` + shellQuote(scriptRel) + ` "$@"`
		args := append([]string{"-c", shellScript, "akes-bash"}, userArgs...)
		return "/bin/sh", args
	default:
		return effectiveBin, append([]string{scriptRel}, userArgs...)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func dedupJoinPath(dirs []string) string {
	seen := make(map[string]bool, len(dirs))
	var out []string
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

type cappedBuffer struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	limit    int
	total    int
	trunc    bool
	redactor *security.Redactor
	onChunk  func(string)
}

func newCappedBuffer(limit int, redactor *security.Redactor, onChunk func(string)) *cappedBuffer {
	return &cappedBuffer{limit: limit, redactor: redactor, onChunk: onChunk}
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.total += len(p)
	remain := c.limit - c.buf.Len()
	var accepted []byte
	if remain > 0 {
		if len(p) > remain {
			accepted = p[:remain]
			c.trunc = true
		} else {
			accepted = p
		}
		_, _ = c.buf.Write(accepted)
	} else {
		c.trunc = true
	}
	c.mu.Unlock()
	if len(accepted) > 0 && c.onChunk != nil {
		chunk := string(accepted)
		if c.redactor != nil {
			chunk = c.redactor.Redact(chunk)
		}
		c.onChunk(chunk)
	}
	return len(p), nil
}

func (c *cappedBuffer) Snapshot() (text string, total int, truncated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text = c.buf.String()
	if c.redactor != nil {
		text = c.redactor.Redact(text)
	}
	if c.trunc {
		text += "\n...[output truncated]"
	}
	return text, c.total, c.trunc
}

var _ = domain.NewID
