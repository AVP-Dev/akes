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
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

// Runner executes approved, queued tasks via isolated Git worktrees, OS/container sandboxes, and CLI agent adapters.
type Runner struct {
	cfg       *config.Config
	tasks     *tasks.Service
	approvals *approvals.Service
	projects  *projects.Service
	agents    *agents.Manager
	git       *git.Client
	github    *github.Client
	logger    *observability.Logger
	redactor  *security.Redactor

	notifyCh chan struct{}
	mu       sync.Mutex
	cancels  map[string]context.CancelFunc
	wg       sync.WaitGroup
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

	// 6. Execute subprocess without shell interpolation.
	cmd := exec.CommandContext(taskCtx, sbRes.Binary, sbRes.Args...)
	cmd.Dir = spec.WorkDir
	cmd.Env = sbRes.Env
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

	checks, changedFiles, diffPath, scopeViolation := r.verifyWorkspace(context.Background(), t, execID, wsDir, isGitRepo, exitCode)
	ex.Checks = checks
	ex.ChangedFiles = changedFiles
	ex.DiffPath = diffPath
	ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)

	if exitCode != 0 {
		ex.Status = "failed"
		ex.ErrorMessage = fmt.Sprintf("agent exited with code %d", exitCode)
		if waitErr != nil {
			ex.ErrorMessage += ": " + r.redactor.Redact(waitErr.Error())
		}
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "failed", ex.ErrorMessage)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskFailed, ex.ErrorMessage)
		return
	}

	if scopeViolation != "" {
		ex.Status = "blocked"
		ex.ErrorMessage = scopeViolation
		_ = r.tasks.SaveExecution(context.Background(), ex)
		r.tasks.RecordEvent(context.Background(), t.ID, execID, "blocked", scopeViolation)
		_, _ = r.tasks.Transition(context.Background(), t.ID, domain.TaskBlocked, scopeViolation)
		return
	}

	ex.Status = "completed"
	_ = r.tasks.SaveExecution(context.Background(), ex)
	summary := fmt.Sprintf("Agent %s exited 0; %d file(s) changed in %s", ad.Name(), len(changedFiles), wsDir)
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
							if st, sErr := r.git.Status(ctx, p.LocalPath); sErr == nil {
								base = st.HeadSHA
							}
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

func (r *Runner) verifyWorkspace(ctx context.Context, t tasks.Task, execID, wsDir string, isGitRepo bool, exitCode int) (checks []tasks.Check, changed []string, diffPath string, scopeViolation string) {
	checks = append(checks, tasks.Check{
		Name:    "exit_code",
		Ran:     true,
		Passed:  exitCode == 0,
		Details: fmt.Sprintf("exit_code=%d", exitCode),
	})

	if isGitRepo {
		files, err := r.git.ChangedFiles(ctx, wsDir)
		if err == nil {
			changed = files
		}
		diff, dErr := r.git.WorktreeDiff(ctx, wsDir, t.BaseCommitSHA)
		if dErr == nil && diff != "" {
			diffPath = filepath.Join(r.cfg.Storage.ArtifactsDir, fmt.Sprintf("diff-%s.patch", execID))
			_ = os.WriteFile(diffPath, []byte(r.redactor.Redact(diff)), 0o600)
		}
	}

	// Scope & sensitive path verification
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
	checks = append(checks, tasks.Check{
		Name:    "scope_boundary",
		Ran:     true,
		Passed:  scopeViolation == "",
		Details: fmt.Sprintf("changed_files=%d", len(changed)),
	})
	checks = append(checks, tasks.Check{
		Name:    "project_tests",
		Ran:     false,
		Passed:  true,
		Details: "Automated project test runner not configured for this task; review diff and run project checks explicitly.",
	})
	return checks, changed, diffPath, scopeViolation
}

// PublishTask commits worktree changes, pushes branch, and optionally opens a PR after explicit PUBLISH approval.
func (r *Runner) PublishTask(ctx context.Context, taskID, grantedBy, commitMsg string, createPR bool, prTitle, prBody string) (string, error) {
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
	prURL := ""
	if createPR && t.ProjectID != "" && r.github != nil {
		p, pErr := r.projects.Get(ctx, t.ProjectID)
		if pErr == nil && p.GitHubFullName != "" {
			if prTitle == "" {
				prTitle = t.Title
			}
			pr, err := r.github.CreatePullRequest(ctx, p.GitHubFullName, prTitle, t.BranchName, p.DefaultBranch, prBody)
			if err != nil {
				return sha, err
			}
			prURL = pr.HTMLURL
		}
	}
	r.tasks.UpdateWorkspaceInfo(ctx, t.ID, "", "", "", prURL)
	r.tasks.RecordEvent(ctx, t.ID, "", "published", fmt.Sprintf("Committed %s, pushed %s %s", sha, t.BranchName, prURL))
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
	fmt.Fprintf(&sb, "Workspace: %s\n", wsDir)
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
	if len(t.AcceptanceCriteria) > 0 {
		sb.WriteString("\n## Acceptance Criteria\n")
		for _, a := range t.AcceptanceCriteria {
			fmt.Fprintf(&sb, "- %s\n", a)
		}
	}
	if len(t.AllowedScope) > 0 {
		fmt.Fprintf(&sb, "\n## Allowed Scope\nOnly modify files under: %s\n", strings.Join(t.AllowedScope, ", "))
	}
	if projRules != "" {
		fmt.Fprintf(&sb, "\n## Project Rules\n%s\n", projRules)
	}
	return sb.String()
}
