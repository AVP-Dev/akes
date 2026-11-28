package execution

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

// Runner executes approved, queued tasks via isolated Git worktrees, OS/container sandboxes, and CLI agent adapters.
type Runner struct {
	cfg       *config.Config
	cfgPath   string
	tasks     *tasks.Service
	approvals *approvals.Service
	projects  *projects.Service
	agents    *agents.Manager
	git       *git.Client
	github    *github.Client
	critic    *review.Critic
	logger    *observability.Logger
	redactor  *security.Redactor

	notifyCh  chan struct{}
	mu        sync.Mutex
	publishMu sync.Mutex
	cancels   map[string]context.CancelFunc
	wg        sync.WaitGroup
}

func NewRunner(
	cfg *config.Config,
	taskSvc *tasks.Service,
	aprSvc *approvals.Service,
	projSvc *projects.Service,
	agentMgr *agents.Manager,
	gitCli *git.Client,
	ghCli *github.Client,
	logger *observability.Logger,
	redactor *security.Redactor,
) *Runner {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	r := &Runner{
		cfg:       cfg,
		tasks:     taskSvc,
		approvals: aprSvc,
		projects:  projSvc,
		agents:    agentMgr,
		git:       gitCli,
		github:    ghCli,
		logger:    logger,
		redactor:  redactor,
		notifyCh:  make(chan struct{}, 16),
		cancels:   make(map[string]context.CancelFunc),
	}
	taskSvc.SetQueueNotifier(r.Notify)
	return r
}

// SetCritic attaches an independent AKES Critic evaluator to verify completed runs.
func (r *Runner) SetCritic(c *review.Critic) {
	r.critic = c
}

// SetConfigPath stores the active config file path so sandboxes can mask it.
func (r *Runner) SetConfigPath(cfgPath string) {
	r.cfgPath = cfgPath
}

// SetGitHubClient updates the GitHub client when settings change at runtime.
func (r *Runner) SetGitHubClient(ghCli *github.Client) {
	r.publishMu.Lock()
	defer r.publishMu.Unlock()
	r.github = ghCli
}

// Notify wakes up worker goroutines immediately when a task is queued.
func (r *Runner) Notify() {
	select {
	case r.notifyCh <- struct{}{}:
	default:
	}
}

// Start recovers interrupted tasks from any prior crash and launches worker goroutines.
func (r *Runner) Start(ctx context.Context) error {
	if n, err := r.tasks.RecoverInterrupted(ctx); err != nil {
		return err
	} else if n > 0 && r.logger != nil {
		r.logger.Warn(ctx, "recovered interrupted tasks from previous run", "count", n)
	}
	if removed := r.CleanupOldWorkspaces(ctx); removed > 0 && r.logger != nil {
		r.logger.Info(ctx, "cleaned up expired workspaces/artifacts", "count", removed)
	}

	workers := r.cfg.Execution.MaxConcurrentTasks
	if workers <= 0 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		r.wg.Add(1)
		go r.workerLoop(ctx)
	}
	return nil
}

// Wait blocks until all workers exit cleanly.
func (r *Runner) Wait() {
	r.wg.Wait()
}

// CancelTask cancels an active running task by ID.
func (r *Runner) CancelTask(ctx context.Context, taskID string) error {
	r.mu.Lock()
	cancel, running := r.cancels[taskID]
	r.mu.Unlock()
	if running && cancel != nil {
		cancel()
		return nil
	}
	_, err := r.tasks.Transition(ctx, taskID, domain.TaskCancelled, "cancelled by user")
	return err
}

func (r *Runner) workerLoop(ctx context.Context) {
	defer r.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		t, claimed, err := r.tasks.ClaimNextQueued(ctx)
		if err != nil && r.logger != nil {
			r.logger.Error(ctx, "claim task error", "err", err)
		}
		if claimed {
			r.executeClaimedTask(ctx, t)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-r.notifyCh:
		case <-ticker.C:
		}
	}
}

func (r *Runner) executeClaimedTask(parentCtx context.Context, t tasks.Task) {
	runCtx := domain.WithCorrelationID(parentCtx, domain.NewID("run"))
	timeout := time.Duration(r.cfg.Execution.TaskTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	taskCtx, cancel := context.WithTimeout(runCtx, timeout)
	defer cancel()

	r.mu.Lock()
	r.cancels[t.ID] = cancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.cancels, t.ID)
		r.mu.Unlock()
	}()

	execID := domain.NewID("exec")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	ex := tasks.Execution{
		ID:          execID,
		TaskID:      t.ID,
		AgentName:   t.AssignedAgent,
		Status:      "running",
		Attempt:     1,
		HeartbeatAt: now,
		StartedAt:   now,
	}

	failBlock := func(target domain.TaskStatus, errMsg string) {
		if errors.Is(taskCtx.Err(), context.Canceled) {
			target = domain.TaskCancelled
			errMsg = "execution cancelled by user"
		}
		safeErr := r.redactor.Redact(errMsg)
		ex.Status = string(target)
		ex.ErrorMessage = safeErr
		ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, string(target), safeErr)
		_, _ = r.tasks.Transition(context.Background(), t.ID, target, safeErr)
	}

	// 1. Server-side approval verification bound to exact SpecHash!
	if _, err := r.approvals.Verify(taskCtx, t.ID, t.SpecHash, domain.AccessExecute); err != nil {
		failBlock(domain.TaskBlocked, fmt.Sprintf("approval check failed: %v", err))
		return
	}

	// 2. Select CLI agent adapter.
	var ad agents.Adapter
	var ok bool
	if t.AssignedAgent != "" {
		ad, ok = r.agents.Get(t.AssignedAgent)
	} else {
		ad, ok = r.agents.FirstAvailable(taskCtx)
	}
	if !ok {
		failBlock(domain.TaskBlocked, "no available CLI agent adapter configured")
		return
	}
	ex.AgentName = ad.Name()
	if err := ad.ValidateConfiguration(); err != nil {
		failBlock(domain.TaskBlocked, fmt.Sprintf("agent %s unavailable: %v", ad.Name(), err))
		return
	}

	// 3. Prepare isolated workspace (Git worktree for Git projects, isolated dir otherwise).
	wsDir, branchName, isGitRepo, projRules, err := r.prepareWorkspace(taskCtx, t)
	if err != nil {
		failBlock(domain.TaskBlocked, fmt.Sprintf("prepare workspace: %v", err))
		return
	}
	ex.WorktreePath = wsDir
	r.tasks.UpdateWorkspaceInfo(taskCtx, t.ID, wsDir, branchName, "", "")

	// 4. Build prompt and CLI launch spec.
	lastMsgFile := filepath.Join(r.cfg.Storage.ArtifactsDir, fmt.Sprintf("lastmsg-%s.txt", execID))
	prompt := buildAgentPrompt(t, wsDir, projRules)
	spec, err := ad.BuildCommand(agents.LaunchRequest{
		WorkspaceDir: wsDir,
		Prompt:       prompt,
		LastMsgFile:  lastMsgFile,
	})
	if err != nil {
		failBlock(domain.TaskBlocked, fmt.Sprintf("build agent command: %v", err))
		return
	}

	// 5. Wrap inside OS/container sandbox (fail-closed unless explicitly permitted!).
	sbRes, err := security.WrapCommand(security.SandboxSpec{
		Mode:              r.cfg.Execution.SandboxMode,
		AllowUnisolated:   r.cfg.Execution.AllowUnisolated,
		ExplicitTaskAllow: t.AllowUnisolated,
		WorkspaceDir:      wsDir,
		DataDir:           r.cfg.Storage.DataDir,
		ConfigPath:        r.cfgPath,
		ExecID:            execID,
		AllowNetwork:      r.cfg.Execution.AllowNetworkInSandbox,
		DockerImage:       r.cfg.Execution.DockerSandboxImage,
		MaxMemoryMB:       r.cfg.Execution.MaxMemoryMB,
		AllowedEnvVars:    r.cfg.Execution.AllowedEnvVars,
	}, spec.Binary, spec.Args)
	if err != nil {
		failBlock(domain.TaskBlocked, fmt.Sprintf("sandbox blocked execution: %v", err))
		return
	}
	defer sbRes.Cleanup()

	ex.SandboxType = string(sbRes.Kind)
	ex.CommandSummary = spec.CommandSummary
	if sbRes.WarningMsg != "" {
		r.tasks.RecordEvent(taskCtx, t.ID, execID, "sandbox_warning", sbRes.WarningMsg)
	}

	logPath := filepath.Join(r.cfg.Storage.LogsDir, fmt.Sprintf("exec-%s.log", execID))
	ex.LogPath = logPath
	_ = r.tasks.SaveExecution(taskCtx, ex)
	r.tasks.RecordEvent(taskCtx, t.ID, execID, "started", fmt.Sprintf("Started %s in %s sandbox", ad.Name(), sbRes.Kind))

	// 6. Execute subprocess in its own process group without shell interpolation so cancellation kills all children.
	cmd := exec.CommandContext(taskCtx, sbRes.Binary, sbRes.Args...)
	cmd.Dir = spec.WorkDir
	cmd.Env = sbRes.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		failBlock(domain.TaskFailed, fmt.Sprintf("open execution log: %v", err))
		return
	}
	defer logFile.Close()

	stdoutPipe, _ := cmd.StdoutPipe()
	stderrPipe, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		failBlock(domain.TaskFailed, fmt.Sprintf("start subprocess: %v", err))
		return
	}
	ex.PID = cmd.Process.Pid
	_ = r.tasks.SaveExecution(taskCtx, ex)

	// Heartbeat loop
	hbStop := make(chan struct{})
	go func() {
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-tk.C:
				ex.HeartbeatAt = time.Now().UTC().Format(time.RFC3339Nano)
				_ = r.tasks.SaveExecution(context.Background(), ex)
			}
		}
	}()

	var streamWG sync.WaitGroup
	var logMu sync.Mutex
	const maxLogBytes = 2 * 1024 * 1024
	var writtenBytes int64
	streamReader := func(rd io.Reader, label string) {
		defer streamWG.Done()
		sc := bufio.NewScanner(rd)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := r.redactor.Redact(sc.Text())
			logMu.Lock()
			if writtenBytes < maxLogBytes {
				n, _ := fmt.Fprintf(logFile, "[%s] %s\n", label, line)
				writtenBytes += int64(n)
			}
			logMu.Unlock()
		}
	}
	streamWG.Add(2)
	go streamReader(stdoutPipe, "out")
	go streamReader(stderrPipe, "err")
	streamWG.Wait()

	waitErr := cmd.Wait()
	close(hbStop)

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	ex.ExitCode = &exitCode

	if errors.Is(taskCtx.Err(), context.Canceled) {
		failBlock(domain.TaskCancelled, "execution cancelled by user")
		return
	}

	// 7. Verification Phase (independent of agent text output!)
	if _, err := r.tasks.Transition(context.Background(), t.ID, domain.TaskVerifying, "verifying workspace diff and scope"); err != nil {
		failBlock(domain.TaskFailed, err.Error())
		return
	}

	snap, checks, changedFiles, diffPath, scopeViolation, checkFail, detPassed, projRules, touchedTests := r.verifyWorkspace(context.Background(), t, execID, wsDir, isGitRepo, exitCode)
	ex.Checks = checks
	ex.ChangedFiles = changedFiles
	ex.DiffPath = diffPath
	ex.RevisionID = snap.RevisionID
	ex.PatchSHA256 = snap.PatchSHA256
	ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)

	if exitCode != 0 {
		ex.Status = "failed"
		ex.ErrorMessage = fmt.Sprintf("agent exited with code %d", exitCode)
		if waitErr != nil {
			ex.ErrorMessage += ": " + r.redactor.Redact(waitErr.Error())
		}
		if snap.RevisionID != "" {
			r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
		}
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "failed", ex.ErrorMessage)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskFailed, ex.ErrorMessage)
		return
	}

	if scopeViolation != "" {
		ex.Status = "blocked"
		ex.ErrorMessage = scopeViolation
		if snap.RevisionID != "" {
			r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
		}
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "blocked", scopeViolation)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskBlocked, scopeViolation)
		return
	}

	if isGitRepo && len(changedFiles) == 0 {
		noChangesErr := "agent exited 0 without producing any workspace changes"
		ex.Status = "failed"
		ex.ErrorMessage = noChangesErr
		if snap.RevisionID != "" {
			r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
		}
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "failed", noChangesErr)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskFailed, noChangesErr)
		return
	}

	if checkFail != "" {
		ex.Status = "failed"
		ex.ErrorMessage = checkFail
		r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "checks_failed", checkFail)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskFailed, checkFail)
		return
	}

	approvedRev := snap.RevisionID
	if r.critic != nil {
		critRes, critErr := r.critic.EvaluateAndSave(context.Background(), review.ReviewInput{
			Task:                t,
			ExecutionID:         execID,
			Snapshot:            snap,
			Checks:              checks,
			TestOrConfigTouched: touchedTests,
			DeterministicPassed: detPassed,
			ProjectRules:        projRules,
		})
		if errors.Is(critErr, llm.ErrAPIKeyMissing) {
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     false,
				Passed:  false,
				Details: "Critic skipped (LLM API key not configured); human review required.",
			})
		} else if critErr != nil {
			approvedRev = ""
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     true,
				Passed:  false,
				Details: critErr.Error(),
			})
			ex.Status = "blocked"
			ex.ErrorMessage = "critic review failed validation: " + critErr.Error()
			r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
			_ = r.tasks.SaveExecution(context.Background(), ex)
			r.tasks.RecordEvent(context.Background(), t.ID, execID, "blocked", ex.ErrorMessage)
			_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskBlocked, ex.ErrorMessage)
			return
		} else {
			critPassed := critRes.Review.Decision == review.DecisionApprove
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     true,
				Passed:  critPassed,
				Details: fmt.Sprintf("decision=%s review_id=%s summary=%s", critRes.Review.Decision, critRes.Review.ID, critRes.Review.Summary),
			})
			// Re-verify live workspace RevisionID right after Critic review to defeat TOCTOU mutation.
			postSnap, postErr := r.captureWorkspaceSnapshot(context.Background(), wsDir, t.BaseCommitSHA, isGitRepo)
			if postErr != nil || postSnap.RevisionID != snap.RevisionID {
				approvedRev = ""
				msg := "workspace changed during critic review; approval invalidated"
				if postErr != nil {
					msg = fmt.Sprintf("post-review snapshot failed: %v", postErr)
				}
				ex.Status = "blocked"
				ex.ErrorMessage = msg
				r.tasks.SetRevisionInfo(context.Background(), t.ID, postSnap.RevisionID, "")
				_ = r.tasks.SaveExecution(context.Background(), ex)
				r.tasks.RecordEvent(context.Background(), t.ID, execID, "blocked", msg)
				_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskBlocked, msg)
				return
			}
			if !critPassed {
				approvedRev = ""
				msg := fmt.Sprintf("critic verdict=%s (%s): %s", critRes.Review.Decision, critRes.Review.ID, critRes.Review.Summary)
				ex.Status = "blocked"
				ex.ErrorMessage = msg
				r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, "")
				_ = r.tasks.SaveExecution(context.Background(), ex)
				r.tasks.RecordEvent(context.Background(), t.ID, execID, "critic_rejected", msg)
				_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskBlocked, msg)
				return
			}
		}
	}

	ex.Status = "completed"
	_ = r.tasks.SaveExecution(context.Background(), ex)
	r.tasks.SetRevisionInfo(context.Background(), t.ID, snap.RevisionID, approvedRev)
	summary := fmt.Sprintf("Agent %s exited 0; %d file(s) changed in %s (revision %s)", ad.Name(), len(changedFiles), wsDir, snap.RevisionID)
	r.tasks.UpdateWorkspaceInfo(context.Background(), t.ID, wsDir, branchName, summary, "")
	r.tasks.RecordEvent(context.Background(), t.ID, execID, "completed", summary)
	_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskCompleted, summary)
}

func (r *Runner) prepareWorkspace(ctx context.Context, t tasks.Task) (wsDir string, branchName string, isGitRepo bool, rules string, err error) {
	wsDir = filepath.Join(r.cfg.Storage.WorkspacesDir, t.ID)
	branchName = "akes/" + strings.ReplaceAll(t.ID, "_", "-")

	if t.ProjectID != "" && r.projects != nil {
		p, pErr := r.projects.Get(ctx, t.ProjectID)
		if pErr == nil {
			rules = p.RulesMD
			if p.LocalPath != "" {
				if _, stErr := os.Stat(filepath.Join(p.LocalPath, ".git")); stErr == nil {
					isGitRepo = true
					// Reuse existing worktree if already created, otherwise add at pinned BaseCommitSHA
					if _, wtErr := os.Stat(wsDir); errors.Is(wtErr, os.ErrNotExist) {
						base := t.BaseCommitSHA
						if base == "" {
							st, sErr := r.git.Status(ctx, p.LocalPath)
							if sErr != nil {
								return "", "", true, rules, fmt.Errorf("inspect project git status: %w", sErr)
							}
							base = st.HeadSHA
						}
						if base == "" {
							return "", "", true, rules, errors.New("repository has no commits yet (unborn HEAD); create an initial commit before executing tasks")
						}
						if err := r.git.WorktreeAdd(ctx, p.LocalPath, wsDir, branchName, base); err != nil {
							return "", "", true, rules, err
						}
					}
					return wsDir, branchName, true, rules, nil
				}
			}
		}
	}

	if err := os.MkdirAll(wsDir, 0o750); err != nil {
		return "", "", false, rules, err
	}
	return wsDir, "", false, rules, nil
}

func (r *Runner) captureWorkspaceSnapshot(ctx context.Context, wsDir, baseCommitSHA string, isGitRepo bool) (git.RevisionSnapshot, error) {
	if isGitRepo {
		return r.git.CaptureRevisionSnapshot(ctx, wsDir, baseCommitSHA, git.DefaultMaxPatchBytes)
	}
	return git.CaptureDirectorySnapshot(wsDir, git.DefaultMaxPatchBytes)
}

func (r *Runner) verifyWorkspace(ctx context.Context, t tasks.Task, execID, wsDir string, isGitRepo bool, exitCode int) (
	snap git.RevisionSnapshot,
	checks []tasks.Check,
	changed []string,
	diffPath string,
	scopeViolation string,
	checkFailure string,
	detPassed bool,
	projRules string,
	touchedTests []string,
) {
	checks = append(checks, tasks.Check{
		Name:    "exit_code",
		Ran:     true,
		Passed:  exitCode == 0,
		Details: fmt.Sprintf("exit_code=%d", exitCode),
	})

	var snapErr error
	if isGitRepo {
		if err := verifyWorktreeGitFile(wsDir); err != nil {
			scopeViolation = err.Error()
		} else {
			snap, snapErr = r.git.CaptureRevisionSnapshot(ctx, wsDir, t.BaseCommitSHA, git.DefaultMaxPatchBytes)
			if snapErr != nil {
				scopeViolation = snapErr.Error()
			} else {
				changed = snap.ChangedPaths
				if snap.Patch != "" {
					diffPath = filepath.Join(r.cfg.Storage.ArtifactsDir, fmt.Sprintf("diff-%s.patch", execID))
					_ = os.WriteFile(diffPath, []byte(r.redactor.Redact(snap.Patch)), 0o600)
				}
			}
		}
	} else {
		snap, snapErr = git.CaptureDirectorySnapshot(wsDir, git.DefaultMaxPatchBytes)
		if snapErr != nil {
			scopeViolation = snapErr.Error()
		} else {
			changed = snap.ChangedPaths
		}
	}

	checks = append(checks, tasks.Check{
		Name:   "revision_snapshot",
		Ran:    true,
		Passed: snapErr == nil && snap.RevisionID != "",
		Details: func() string {
			if snapErr != nil {
				return snapErr.Error()
			}
			return fmt.Sprintf("revision=%s patch_bytes=%d binary=%v", snap.RevisionID, snap.PatchBytes, snap.HasBinaryChange)
		}(),
	})

	// Scope & sensitive path verification
	if scopeViolation == "" {
		for _, f := range changed {
			if security.IsSensitivePath(f) {
				scopeViolation = fmt.Sprintf("sensitive file modified outside policy: %s", f)
				break
			}
			if len(t.AllowedScope) > 0 && !matchesScope(f, t.AllowedScope) {
				scopeViolation = fmt.Sprintf("changed file %s is outside allowed_scope %v", f, t.AllowedScope)
				break
			}
		}
	}
	hasChanges := !isGitRepo || len(changed) > 0
	checks = append(checks, tasks.Check{
		Name:    "has_changes",
		Ran:     true,
		Passed:  hasChanges,
		Details: fmt.Sprintf("changed_files=%d", len(changed)),
	})
	checks = append(checks, tasks.Check{
		Name:    "scope_boundary",
		Ran:     true,
		Passed:  scopeViolation == "",
		Details: fmt.Sprintf("changed_files=%d", len(changed)),
	})

	touchedTests = DetectTestOrConfigChanges(changed)
	if len(touchedTests) > 0 {
		checks = append(checks, tasks.Check{
			Name:    "test_or_config_modified",
			Ran:     true,
			Passed:  true,
			Details: fmt.Sprintf("files=%v", touchedTests),
		})
	}

	var defs []projects.CheckDef
	if t.ProjectID != "" && r.projects != nil {
		if p, pErr := r.projects.Get(ctx, t.ProjectID); pErr == nil {
			defs = p.Checks
			projRules = p.RulesMD
		}
	}

	reqChecksPassed := true
	if exitCode == 0 && scopeViolation == "" && hasChanges {
		projChecks, ok, failSummary := RunProjectChecks(ctx, r.cfg, r.cfgPath, wsDir, t.AllowUnisolated, r.redactor, defs)
		checks = append(checks, projChecks...)
		reqChecksPassed = ok
		checkFailure = failSummary
	} else {
		checks = append(checks, tasks.Check{
			Name:    "project_checks",
			Ran:     false,
			Passed:  false,
			Details: "Project checks skipped because execution, scope, or diff preconditions failed.",
		})
	}

	detPassed = exitCode == 0 && snapErr == nil && snap.RevisionID != "" && scopeViolation == "" && hasChanges && reqChecksPassed
	return snap, checks, changed, diffPath, scopeViolation, checkFailure, detPassed, projRules, touchedTests
}

// CleanupOldWorkspaces removes old worktrees for cancelled or already-published completed tasks
// beyond WorkspaceRetentionDays, preserving any unpublished work and user history.
func (r *Runner) CleanupOldWorkspaces(ctx context.Context) int {
	days := r.cfg.Storage.WorkspaceRetentionDays
	if days <= 0 {
		return 0
	}
	cutoff := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	list, err := r.tasks.List(ctx, "", "", 200)
	if err != nil {
		return 0
	}
	removed := 0
	for _, t := range list {
		if t.WorktreePath == "" {
			continue
		}
		if t.Status != domain.TaskCancelled && !(t.Status == domain.TaskCompleted && t.PRURL != "") {
			continue
		}
		upd, err := time.Parse(time.RFC3339Nano, t.UpdatedAt)
		if err != nil || upd.After(cutoff) {
			continue
		}
		if _, err := os.Stat(t.WorktreePath); err != nil {
			continue
		}
		if t.ProjectID != "" && r.projects != nil {
			if p, pErr := r.projects.Get(ctx, t.ProjectID); pErr == nil && p.LocalPath != "" {
				if r.git.WorktreeRemove(ctx, p.LocalPath, t.WorktreePath, true) == nil {
					removed++
					continue
				}
			}
		}
		if os.RemoveAll(t.WorktreePath) == nil {
			removed++
		}
	}
	return removed
}

func verifyWorktreeGitFile(wsDir string) error {
	gitPath := filepath.Join(wsDir, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil {
		return fmt.Errorf("worktree .git metadata missing or tampered: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return errors.New("worktree .git metadata was replaced with symlink or directory")
	}
	raw, err := os.ReadFile(gitPath)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(raw)), "gitdir:") {
		return errors.New("worktree .git file is invalid")
	}
	return nil
}

// PublishTask commits worktree changes, pushes branch, and optionally opens a PR after explicit PUBLISH approval.
func (r *Runner) PublishTask(ctx context.Context, taskID, grantedBy, commitMsg string, createPR bool, prTitle, prBody string) (string, error) {
	r.publishMu.Lock()
	defer r.publishMu.Unlock()

	t, err := r.tasks.Get(ctx, taskID)
	if err != nil {
		return "", err
	}
	if t.Status != domain.TaskCompleted {
		return "", fmt.Errorf("task must be completed before publishing, got %s", t.Status)
	}
	if t.WorktreePath == "" || t.BranchName == "" {
		return "", errors.New("task has no git worktree branch to publish")
	}
	if err := verifyWorktreeGitFile(t.WorktreePath); err != nil {
		return "", err
	}
	if t.PRURL != "" && createPR {
		return t.PRURL, nil
	}

	// Verify live workspace state matches the verified/approved revision snapshot (prevents TOCTOU / unreviewed edits).
	expectedRev := t.ApprovedRevisionID
	if expectedRev == "" {
		expectedRev = t.LatestRevisionID
	}
	if expectedRev == "" {
		return "", errors.New("task has no verified revision snapshot; re-run verification before publishing")
	}
	liveSnap, snapErr := r.git.CaptureRevisionSnapshot(ctx, t.WorktreePath, t.BaseCommitSHA, git.DefaultMaxPatchBytes)
	if snapErr != nil {
		return "", fmt.Errorf("verify workspace revision before publish: %w", snapErr)
	}
	if liveSnap.RevisionID != expectedRev {
		r.tasks.SetRevisionInfo(ctx, t.ID, liveSnap.RevisionID, "")
		return "", fmt.Errorf("%w: live=%s verified=%s (workspace modified after verification)", git.ErrRevisionMismatch, liveSnap.RevisionID, expectedRev)
	}
	if r.critic != nil && r.critic.Store() != nil {
		revs, rErr := r.critic.Store().ListByTask(ctx, t.ID)
		if rErr == nil && len(revs) > 0 {
			latestForRev, revErr := r.critic.Store().LatestForRevision(ctx, t.ID, expectedRev)
			if revErr != nil || latestForRev.Decision != review.DecisionApprove {
				return "", fmt.Errorf("cannot publish unapproved revision %s (critic approval missing or rejected)", expectedRev)
			}
		}
	}

	// Grant & verify explicit PUBLISH approval bound to SpecHash
	if _, err := r.approvals.Grant(ctx, t.ID, t.SpecHash, t.ProjectID, domain.AccessPublish, t.AllowedScope, grantedBy, "publish branch/PR"); err != nil {
		return "", err
	}
	if _, err := r.approvals.Verify(ctx, t.ID, t.SpecHash, domain.AccessPublish); err != nil {
		return "", err
	}

	if commitMsg == "" {
		commitMsg = "feat: " + t.Title
	}
	sha, err := r.git.CommitAll(ctx, t.WorktreePath, commitMsg)
	if err != nil {
		return "", err
	}
	if err := r.git.PushBranch(ctx, t.WorktreePath, t.BranchName); err != nil {
		return sha, err
	}
	prURL := t.PRURL
	if createPR && prURL == "" && t.ProjectID != "" && r.github != nil {
		p, pErr := r.projects.Get(ctx, t.ProjectID)
		if pErr == nil && p.GitHubFullName != "" {
			if prTitle == "" {
				prTitle = t.Title
			}
			pr, err := r.github.CreatePullRequest(ctx, p.GitHubFullName, prTitle, t.BranchName, p.DefaultBranch, prBody)
			if err != nil {
				return sha, err
			}
			if strings.HasPrefix(pr.HTMLURL, "https://") || strings.HasPrefix(pr.HTMLURL, "http://") {
				prURL = pr.HTMLURL
			}
		}
	}
	r.tasks.UpdateWorkspaceInfo(ctx, t.ID, "", "", "", prURL)
	r.tasks.RecordEvent(ctx, t.ID, "", "published", fmt.Sprintf("Committed %s (revision %s), pushed %s %s", sha, expectedRev, t.BranchName, prURL))
	return prURL, nil
}

func matchesScope(file string, allowed []string) bool {
	norm := filepath.ToSlash(filepath.Clean(file))
	for _, prefix := range allowed {
		p := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(prefix)), "/")
		if p == "." || p == "*" || norm == p || strings.HasPrefix(norm, p+"/") {
			return true
		}
	}
	return false
}

func buildAgentPrompt(t tasks.Task, wsDir, projRules string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Task: %s\n\n", t.Title)
	fmt.Fprintf(&sb, "Task ID: %s\nSpec Hash: %s\nWorkspace: %s\n", t.ID, t.SpecHash, wsDir)
	if t.BaseCommitSHA != "" {
		fmt.Fprintf(&sb, "Base Commit SHA: %s\n", t.BaseCommitSHA)
	}
	fmt.Fprintf(&sb, "\n## Description\n%s\n", t.Description)
	if len(t.Requirements) > 0 {
		sb.WriteString("\n## Requirements\n")
		for _, r := range t.Requirements {
			fmt.Fprintf(&sb, "- %s\n", r)
		}
	}
	if len(t.Constraints) > 0 {
		sb.WriteString("\n## Constraints\n")
		for _, c := range t.Constraints {
			fmt.Fprintf(&sb, "- %s\n", c)
		}
	}
	if len(t.ForbiddenActions) > 0 {
		sb.WriteString("\n## Forbidden Actions\n")
		for _, f := range t.ForbiddenActions {
			fmt.Fprintf(&sb, "- %s\n", f)
		}
	}
	if len(t.AcceptanceCriteria) > 0 {
		sb.WriteString("\n## Acceptance Criteria\n")
		for _, a := range t.AcceptanceCriteria {
			fmt.Fprintf(&sb, "- %s\n", a)
		}
	}
	if len(t.AllowedScope) > 0 {
		fmt.Fprintf(&sb, "\n## Allowed Scope\nOnly modify files under: %s\n", strings.Join(t.AllowedScope, ", "))
	}
	if len(t.LinkedDecisions) > 0 {
		sb.WriteString("\n## Linked Architectural Decisions\n")
		for _, d := range t.LinkedDecisions {
			fmt.Fprintf(&sb, "- %s\n", d)
		}
	}
	if projRules != "" {
		fmt.Fprintf(&sb, "\n## Project Rules\n%s\n", projRules)
	}
	return sb.String()
}
