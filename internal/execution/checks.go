package execution

// Sandboxed deterministic project checks execution.
// Adapted from TALOS (AVP-Dev/talos, commit e08b8192ce094a39531daa2447014c2609af459d, src/checks.rs):
// - Explicit tool allowlist + relative working_dir validated inside workspace root
// - Isolated execution via security.WrapCommand (no host privileges, no AKES secrets, network disabled)
// - Process-group termination (Setpgid) on timeout or cancel
// - Bounded output capture + SHA-256 hashes; Passed strictly requires ran && exitCode == 0 && !timedOut.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

const (
	defaultCheckTimeoutSec  = 120
	maxCheckOutputHashBytes = 2 * 1024 * 1024
	maxCheckDetailSnippet   = 1500
)

// RunProjectChecks executes configured project checks inside the sandboxed workspace directory.
// It returns structured checks, whether all required checks passed, and a failure summary if any required check failed.
func RunProjectChecks(
	ctx context.Context,
	cfg *config.Config,
	cfgPath string,
	wsDir string,
	allowTaskUnisolated bool,
	redactor *security.Redactor,
	defs []projects.CheckDef,
) (out []tasks.Check, allRequiredPassed bool, failSummary string) {
	allRequiredPassed = true
	if len(defs) == 0 {
		out = append(out, tasks.Check{
			Name:    "project_checks",
			Ran:     false,
			Passed:  false,
			Details: "No automated project checks configured for this project.",
		})
		return out, true, ""
	}

	if err := projects.ValidateCheckDefs(defs); err != nil {
		out = append(out, tasks.Check{
			Name:    "project_checks_validation",
			Ran:     true,
			Passed:  false,
			Details: err.Error(),
		})
		return out, false, err.Error()
	}

	var failures []string
	for _, def := range defs {
		chk := runSingleProjectCheck(ctx, cfg, cfgPath, wsDir, allowTaskUnisolated, redactor, def)
		out = append(out, chk)
		if def.Required && (!chk.Ran || !chk.Passed) {
			allRequiredPassed = false
			failures = append(failures, fmt.Sprintf("%s: %s", chk.Name, chk.Details))
		}
	}
	if len(failures) > 0 {
		failSummary = "required project check(s) failed: " + strings.Join(failures, "; ")
	}
	return out, allRequiredPassed, failSummary
}

func runSingleProjectCheck(
	ctx context.Context,
	cfg *config.Config,
	cfgPath string,
	wsDir string,
	allowTaskUnisolated bool,
	redactor *security.Redactor,
	def projects.CheckDef,
) tasks.Check {
	workDir := wsDir
	if wd := strings.TrimSpace(def.WorkingDir); wd != "" && wd != "." {
		resolved, err := security.SafeJoin(wsDir, wd)
		if err != nil {
			return tasks.Check{
				Name:    "check:" + def.Name,
				Ran:     true,
				Passed:  false,
				Details: fmt.Sprintf("invalid working_dir %q: %v", wd, err),
			}
		}
		workDir = resolved
	}

	sbRes, err := security.WrapCommand(security.SandboxSpec{
		Mode:              cfg.Execution.SandboxMode,
		AllowUnisolated:   cfg.Execution.AllowUnisolated,
		ExplicitTaskAllow: allowTaskUnisolated,
		WorkspaceDir:      wsDir,
		DataDir:           cfg.Storage.DataDir,
		ConfigPath:        cfgPath,
		ExecID:            "chk-" + def.Name,
		AllowNetwork:      false,
		MaxMemoryMB:       cfg.Execution.MaxMemoryMB,
		DockerImage:       cfg.Execution.DockerSandboxImage,
		AllowedEnvVars:    nil, // never pass AKES or user secret env vars into project checks
	}, def.Tool, def.Args)
	if err != nil {
		return tasks.Check{
			Name:    "check:" + def.Name,
			Ran:     false,
			Passed:  false,
			Details: fmt.Sprintf("sandbox blocked check: %v", err),
		}
	}
	defer sbRes.Cleanup()

	timeoutSec := def.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = defaultCheckTimeoutSec
	}
	chkCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(chkCtx, sbRes.Binary, sbRes.Args...)
	if sbRes.Kind == security.SandboxNone || sbRes.Kind == security.SandboxSandboxExec {
		cmd.Dir = workDir
	} else if sbRes.Kind == security.SandboxBwrap && workDir != wsDir {
		// Inside bwrap --chdir defaults to wsDir; wrap working subdir safely without shell by checking cmd.Dir.
		cmd.Dir = workDir
	}
	cmd.Env = sbRes.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutPipe, sErr := cmd.StdoutPipe()
	stderrPipe, eErr := cmd.StderrPipe()
	if sErr != nil || eErr != nil {
		return tasks.Check{
			Name:    "check:" + def.Name,
			Ran:     false,
			Passed:  false,
			Details: "failed to capture check output pipes",
		}
	}

	if err := cmd.Start(); err != nil {
		return tasks.Check{
			Name:    "check:" + def.Name,
			Ran:     true,
			Passed:  false,
			Details: fmt.Sprintf("start failed: %v", err),
		}
	}

	// Ensure whole process group is terminated if timeout/cancel triggers.
	doneKill := make(chan struct{})
	go func() {
		select {
		case <-chkCtx.Done():
			if cmd.Process != nil && cmd.Process.Pid > 0 {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		case <-doneKill:
		}
	}()

	var stdoutTail, stderrTail string
	var stdoutHash, stderrHash string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		stdoutTail, stdoutHash = readBoundedAndHash(stdoutPipe, maxCheckOutputHashBytes, maxCheckDetailSnippet)
	}()
	go func() {
		defer wg.Done()
		stderrTail, stderrHash = readBoundedAndHash(stderrPipe, maxCheckOutputHashBytes, maxCheckDetailSnippet)
	}()
	wg.Wait()
	waitErr := cmd.Wait()
	close(doneKill)

	timedOut := errors.Is(chkCtx.Err(), context.DeadlineExceeded)
	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	passed := (waitErr == nil && exitCode == 0 && !timedOut)
	snippet := strings.TrimSpace(stderrTail)
	if snippet == "" {
		snippet = strings.TrimSpace(stdoutTail)
	}
	if redactor != nil && snippet != "" {
		snippet = redactor.Redact(snippet)
	}
	details := fmt.Sprintf("tool=%s exit=%d timed_out=%v sandbox=%s stdout_sha256=%s stderr_sha256=%s",
		def.Tool, exitCode, timedOut, sbRes.Kind, stdoutHash[:12], stderrHash[:12])
	if snippet != "" {
		details += " | " + strings.ReplaceAll(snippet, "\n", " ")
	}
	return tasks.Check{
		Name:    "check:" + def.Name,
		Ran:     true,
		Passed:  passed,
		Details: details,
	}
}

func readBoundedAndHash(r io.Reader, maxHashBytes, tailLimit int) (tail string, shaHex string) {
	h := sha256.New()
	var buf bytes.Buffer
	tmp := make([]byte, 4096)
	total := 0
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			chunk := tmp[:n]
			if total < maxHashBytes {
				remain := maxHashBytes - total
				if len(chunk) > remain {
					chunk = chunk[:remain]
				}
				_, _ = h.Write(chunk)
				buf.Write(chunk)
				if buf.Len() > tailLimit*2 {
					b := buf.Bytes()
					buf.Reset()
					buf.Write(b[len(b)-tailLimit:])
				}
			}
			total += n
		}
		if err != nil {
			break
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	s := buf.String()
	if len(s) > tailLimit {
		s = s[len(s)-tailLimit:]
	}
	return s, sum
}

// DetectTestOrConfigChanges identifies changed paths touching tests, dependency manifests, or CI configs
// so Critic explicitly inspects them against test weakening or unapproved dependency additions.
func DetectTestOrConfigChanges(changedPaths []string) []string {
	var hits []string
	for _, p := range changedPaths {
		low := strings.ToLower(filepath.ToSlash(p))
		base := filepath.Base(low)
		if strings.HasSuffix(base, "_test.go") ||
			strings.HasPrefix(base, "test_") ||
			strings.Contains(base, ".test.") ||
			strings.Contains(base, ".spec.") ||
			strings.HasPrefix(low, ".github/workflows/") ||
			base == "go.mod" || base == "go.sum" ||
			base == "cargo.toml" || base == "cargo.lock" ||
			base == "package.json" || base == "package-lock.json" ||
			base == "pyproject.toml" || base == "makefile" {
			hits = append(hits, p)
		}
	}
	return hits
}
