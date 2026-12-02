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
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/oscompat"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/usage"
)

// Runner executes approved, queued tasks via isolated Git worktrees, OS/container sandboxes,
// External CLI adapters, or the built-in Native Coding Executor.
type Runner struct {
	cfg                    *config.Config
	cfgPath                string
	store                  *storage.Store
	tasks                  *tasks.Service
	approvals              *approvals.Service
	projects               *projects.Service
	agents                 *agents.Manager
	git                    *git.Client
	github                 *github.Client
	critic                 *review.Critic
	decisionReviewObserver func(context.Context, tasks.Task, []tasks.Check, review.StoredReview)
	llmMgr                 *llm.Manager
	nativeLLM              llm.Provider
	logger                 *observability.Logger
	redactor               *security.Redactor
	usage                  *usage.Store
	storageQuotaFn         func(ctx context.Context, userID string) error

	notifyCh      chan struct{}
	mu            sync.Mutex
	publishMu     sync.Mutex
	cancels       map[string]context.CancelFunc
	activeWriters map[string]bool
	wg            sync.WaitGroup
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
		cfg:           cfg,
		tasks:         taskSvc,
		approvals:     aprSvc,
		projects:      projSvc,
		agents:        agentMgr,
		git:           gitCli,
		github:        ghCli,
		logger:        logger,
		redactor:      redactor,
		notifyCh:      make(chan struct{}, 16),
		cancels:       make(map[string]context.CancelFunc),
		activeWriters: make(map[string]bool),
	}
	taskSvc.SetQueueNotifier(r.Notify)
	return r
}

// SetCritic attaches an independent AKES Critic evaluator to verify completed runs.
func (r *Runner) SetCritic(c *review.Critic) {
	r.critic = c
}

func (r *Runner) SetDecisionReviewObserver(observer func(context.Context, tasks.Task, []tasks.Check, review.StoredReview)) {
	r.decisionReviewObserver = observer
}

// SetNativeExecutorDeps wires SQLite storage and LLM Manager needed by Native Executor.
func (r *Runner) SetNativeExecutorDeps(store *storage.Store, llmMgr *llm.Manager) {
	r.store = store
	r.llmMgr = llmMgr
}

// SetNativeProvider injects a dedicated or mock LLM provider for Native Writer (useful for tests or dedicated profiles).
func (r *Runner) SetNativeProvider(p llm.Provider) {
	r.nativeLLM = p
}

func (r *Runner) acquireWriterLock(wsDir string) bool {
	abs := wsDir
	if a, err := filepath.Abs(wsDir); err == nil {
		abs = a
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.activeWriters[abs] {
		return false
	}
	r.activeWriters[abs] = true
	return true
}

func (r *Runner) releaseWriterLock(wsDir string) {
	abs := wsDir
	if a, err := filepath.Abs(wsDir); err == nil {
		abs = a
	}
	r.mu.Lock()
	delete(r.activeWriters, abs)
	r.mu.Unlock()
}

// SetConfigPath stores the active config file path so sandboxes can mask it.
func (r *Runner) SetConfigPath(cfgPath string) {
	r.cfgPath = cfgPath
}

// SetUsageStore registers a usage Store for recording external CLI execution events.
func (r *Runner) SetUsageStore(u *usage.Store) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage = u
}

// SetStorageQuotaCheck registers a callback enforcing per-user storage limits before creating task workspaces.
func (r *Runner) SetStorageQuotaCheck(fn func(ctx context.Context, userID string) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.storageQuotaFn = fn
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

// ActiveTaskCount returns the number of tasks currently executing in the runner pool.
func (r *Runner) ActiveTaskCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.cancels)
}

// Wait blocks until all workers exit cleanly.
func (r *Runner) Wait() {
	r.wg.Wait()
}

// WaitWithTimeout blocks until all workers exit or ctx expires.
func (r *Runner) WaitWithTimeout(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CancelTask cancels an active running task by ID.
// CancelTask cancels a running task (if active) or transitions a queued/draft task to cancelled after verifying ownership.
func (r *Runner) CancelTask(ctx context.Context, taskID string) error {
	if _, err := r.tasks.Get(ctx, taskID); err != nil {
		return err
	}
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
	defer func() {
		if rec := recover(); rec != nil && r.logger != nil {
			r.logger.Error(context.Background(), "task runner worker panic", "err", fmt.Sprintf("%v", rec))
		}
	}()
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
	runCtx = domain.WithTaskID(runCtx, t.ID)
	if t.UserID != "" {
		runCtx = domain.WithUser(runCtx, &domain.User{ID: t.UserID})
	}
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

	makeExec := func(attempt int, agentName, wsDir string) tasks.Execution {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		return tasks.Execution{
			ID:           domain.NewID("exec"),
			TaskID:       t.ID,
			AgentName:    agentName,
			Status:       "running",
			Attempt:      attempt,
			WorktreePath: wsDir,
			HeartbeatAt:  now,
			StartedAt:    now,
		}
	}

	failTask := func(ex tasks.Execution, target domain.TaskStatus, errMsg string) {
		if errors.Is(taskCtx.Err(), context.Canceled) {
			target = domain.TaskCancelled
			errMsg = "execution cancelled by user"
		}
		safeErr := r.redactor.Redact(errMsg)
		ex.Status = string(target)
		ex.ErrorMessage = safeErr
		ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), ex)
		r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, string(target), safeErr)
		_, _ = r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, target, safeErr)
	}

	// 1. Server-side approval verification bound to exact SpecHash!
	if _, err := r.approvals.Verify(taskCtx, t.ID, t.SpecHash, domain.AccessExecute); err != nil {
		failTask(makeExec(1, t.AssignedAgent, ""), domain.TaskBlocked, fmt.Sprintf("approval check failed: %v", err))
		return
	}

	// 2. Resolve Executor (Native Coding Executor or External CLI adapter).
	ad, isNative, resErr := r.resolveExecutor(taskCtx, t)
	if resErr != nil {
		failTask(makeExec(1, t.AssignedAgent, ""), domain.TaskBlocked, resErr.Error())
		return
	}
	executorName := "native"
	if !isNative {
		executorName = ad.Name()
	}

	// 3. Prepare isolated workspace (Git worktree for Git projects, isolated dir otherwise).
	wsDir, branchName, isGitRepo, projRules, err := r.prepareWorkspace(taskCtx, t)
	if err != nil {
		failTask(makeExec(1, executorName, ""), domain.TaskBlocked, fmt.Sprintf("prepare workspace: %v", err))
		return
	}
	r.tasks.UpdateWorkspaceInfo(taskCtx, t.ID, wsDir, branchName, "", "")

	// Enforce single-writer invariant on wsDir (prevents two concurrent writers mutating same worktree).
	if !r.acquireWriterLock(wsDir) {
		failTask(makeExec(1, executorName, wsDir), domain.TaskBlocked, "concurrent writer already active in workspace: "+wsDir)
		return
	}
	defer r.releaseWriterLock(wsDir)

	// Restore execution/review/budget history (supports crash recovery and executor switch mid-cycle).
	prevExecs, _ := r.tasks.ListExecutions(context.WithoutCancel(taskCtx), t.ID)
	var prevReviews []review.StoredReview
	if r.critic != nil && r.critic.Store() != nil {
		prevReviews, _ = r.critic.Store().ListByTask(context.WithoutCancel(taskCtx), t.ID)
	}
	budget := newAutonomyBudget(t, r.cfg.Execution.MaxLLMCallsPerTask, r.cfg.Execution.MaxTokensPerTask, timeout)
	stagnation := seedStagnationFromHistory(prevExecs, prevReviews)

	nextAttemptNum := len(prevExecs) + 1
	prompt := buildAgentPrompt(t, wsDir, projRules)
	// If resuming after prior failed checks or Critic feedback, provide restored correction packet immediately.
	if len(prevReviews) > 0 && prevReviews[0].Decision == review.DecisionRequestChanges {
		var prevSnap git.RevisionSnapshot
		if curSnap, sErr := r.captureWorkspaceSnapshot(context.WithoutCancel(taskCtx), wsDir, t.BaseCommitSHA, isGitRepo); sErr == nil {
			prevSnap = curSnap
		}
		var prevChecks []tasks.Check
		if len(prevExecs) > 0 {
			prevChecks = prevExecs[0].Checks
		}
		prompt = buildCorrectionPrompt(t, wsDir, projRules, budget.CorrectionsUsed+1, prevSnap, prevChecks, &prevReviews[0], r.redactor)
	} else if len(prevExecs) > 0 && prevExecs[0].Status == "checks_failed" {
		var prevSnap git.RevisionSnapshot
		if curSnap, sErr := r.captureWorkspaceSnapshot(context.WithoutCancel(taskCtx), wsDir, t.BaseCommitSHA, isGitRepo); sErr == nil {
			prevSnap = curSnap
		}
		prompt = buildCorrectionPrompt(t, wsDir, projRules, budget.CorrectionsUsed+1, prevSnap, prevExecs[0].Checks, nil, r.redactor)
	}

	for iter := 0; ; iter++ {
		attempt := nextAttemptNum + iter
		ex := makeExec(attempt, executorName, wsDir)

		var exitCode int
		var waitErr, launchErr error
		if isNative {
			exitCode, waitErr, launchErr = r.runNativeAttempt(taskCtx, t, &ex, wsDir, prompt, budget)
		} else {
			exitCode, waitErr, launchErr = r.runWriterSubprocess(taskCtx, t, &ex, ad, wsDir, prompt)
			budget.RecordExternalUnknownTokens()
		}
		r.persistBudget(t.ID, budget)
		if launchErr != nil {
			failTask(ex, domain.TaskBlocked, launchErr.Error())
			return
		}
		if errors.Is(taskCtx.Err(), context.Canceled) {
			failTask(ex, domain.TaskCancelled, "execution cancelled by user")
			return
		}
		if errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
			failTask(ex, domain.TaskBlocked, fmt.Sprintf("execution duration budget exceeded (%s)", timeout))
			return
		}

		// Transition to verifying phase (independent of writer output claims).
		if _, err := r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, domain.TaskVerifying, fmt.Sprintf("verifying attempt %d", attempt)); err != nil {
			failTask(ex, domain.TaskFailed, err.Error())
			return
		}

		snap, checks, changedFiles, diffPath, scopeViolation, checkFail, detPassed, loadedRules, touchedTests :=
			r.verifyWorkspace(context.WithoutCancel(taskCtx), t, ex.ID, wsDir, isGitRepo, exitCode)
		if loadedRules != "" {
			projRules = loadedRules
		}
		ex.Checks = checks
		ex.ChangedFiles = changedFiles
		ex.DiffPath = diffPath
		ex.RevisionID = snap.RevisionID
		ex.PatchSHA256 = snap.PatchSHA256
		ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)

		if exitCode != 0 {
			msg := fmt.Sprintf("agent exited with code %d", exitCode)
			if waitErr != nil {
				msg += ": " + r.redactor.Redact(waitErr.Error())
			}
			if snap.RevisionID != "" {
				r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			}
			failTask(ex, domain.TaskFailed, msg)
			return
		}
		if scopeViolation != "" {
			if snap.RevisionID != "" {
				r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			}
			failTask(ex, domain.TaskBlocked, scopeViolation)
			return
		}
		if isGitRepo && len(changedFiles) == 0 {
			if snap.RevisionID != "" {
				r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			}
			failTask(ex, domain.TaskFailed, "agent exited 0 without producing any workspace changes")
			return
		}

		if stagReason, ok := stagnation.ObservePatch(snap.PatchSHA256); !ok {
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			failTask(ex, domain.TaskBlocked, stagReason)
			return
		}

		if checkFail != "" {
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			if reason := budget.ExhaustionReason(); reason != "" {
				target := domain.TaskBlocked
				if budget.MaxCorrections == 0 {
					target = domain.TaskFailed
				}
				failTask(ex, target, checkFail+" ("+reason+")")
				return
			}
			budget.CorrectionsUsed++
			r.tasks.SetCorrectionState(context.WithoutCancel(taskCtx), t.ID, budget.CorrectionsUsed, 0)
			ex.Status = "checks_failed"
			ex.ErrorMessage = r.redactor.Redact(checkFail)
			_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), ex)
			r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, "correction_scheduled", fmt.Sprintf("Required checks failed; starting correction %d/%d", budget.CorrectionsUsed, budget.MaxCorrections))
			if _, trErr := r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, domain.TaskRunning, fmt.Sprintf("correction %d/%d after failed checks", budget.CorrectionsUsed, budget.MaxCorrections)); trErr != nil {
				failTask(ex, domain.TaskFailed, trErr.Error())
				return
			}
			prompt = buildCorrectionPrompt(t, wsDir, projRules, budget.CorrectionsUsed, snap, checks, nil, r.redactor)
			continue
		}

		approvedRev := ""
		if r.critic == nil {
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     false,
				Passed:  false,
				Details: "Critic unavailable; mandatory review required before completion/publication.",
			})
			failTask(ex, domain.TaskBlocked, "critic evaluator is not configured; re-run review once Critic is available")
			return
		}

		critRes, critErr := r.critic.EvaluateAndSave(context.WithoutCancel(taskCtx), review.ReviewInput{
			Task:                t,
			ExecutionID:         ex.ID,
			Snapshot:            snap,
			Checks:              checks,
			TestOrConfigTouched: touchedTests,
			DeterministicPassed: detPassed,
			ProjectRules:        projRules,
		})
		if critErr == nil && r.decisionReviewObserver != nil {
			r.decisionReviewObserver(context.WithoutCancel(taskCtx), t, checks, critRes.Review)
		}
		budget.RecordLLM(critRes.LLMCalls, critRes.Tokens)
		r.persistBudget(t.ID, budget)

		if errors.Is(critErr, llm.ErrAPIKeyMissing) {
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     false,
				Passed:  false,
				Details: "Critic skipped (LLM API key not configured); mandatory review required before completion/publication.",
			})
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			ex.Status = "review_pending"
			ex.ErrorMessage = "critic review required (LLM API key not configured); re-run review once LLM is available"
			_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), ex)
			r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, "blocked", ex.ErrorMessage)
			_, _ = r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, domain.TaskBlocked, ex.ErrorMessage)
			return
		} else if critErr != nil {
			ex.Checks = append(ex.Checks, tasks.Check{
				Name:    "project_critic",
				Ran:     true,
				Passed:  false,
				Details: critErr.Error(),
			})
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			failTask(ex, domain.TaskBlocked, "critic review failed validation: "+critErr.Error())
			return
		}

		critPassed := critRes.Review.Decision == review.DecisionApprove
		ex.Checks = append(ex.Checks, tasks.Check{
			Name:    "project_critic",
			Ran:     true,
			Passed:  critPassed,
			Details: fmt.Sprintf("decision=%s review_id=%s summary=%s", critRes.Review.Decision, critRes.Review.ID, critRes.Review.Summary),
		})
		// Re-verify live workspace RevisionID right after Critic review to defeat TOCTOU mutation.
		postSnap, postErr := r.captureWorkspaceSnapshot(context.WithoutCancel(taskCtx), wsDir, t.BaseCommitSHA, isGitRepo)
		if postErr != nil || postSnap.RevisionID != snap.RevisionID {
			msg := "workspace changed during critic review; approval invalidated"
			if postErr != nil {
				msg = fmt.Sprintf("post-review snapshot failed: %v", postErr)
			}
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, postSnap.RevisionID, "")
			failTask(ex, domain.TaskBlocked, msg)
			return
		}

		if critRes.Review.Decision == review.DecisionBlocked {
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			failTask(ex, domain.TaskBlocked, fmt.Sprintf("critic verdict=blocked (%s): %s", critRes.Review.ID, critRes.Review.Summary))
			return
		}
		if critRes.Review.Decision == review.DecisionRequestChanges {
			r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, "")
			if repReason, repOK := stagnation.ObserveFindings(critRes.Review.Findings); !repOK {
				failTask(ex, domain.TaskBlocked, repReason)
				return
			}
			if reason := budget.ExhaustionReason(); reason != "" {
				failTask(ex, domain.TaskBlocked, fmt.Sprintf("critic requested changes (%s) and %s: %s", critRes.Review.ID, reason, critRes.Review.Summary))
				return
			}
			budget.CorrectionsUsed++
			r.tasks.SetCorrectionState(context.WithoutCancel(taskCtx), t.ID, budget.CorrectionsUsed, 0)
			ex.Status = "changes_requested"
			ex.ErrorMessage = r.redactor.Redact(fmt.Sprintf("critic (%s) requested changes: %s", critRes.Review.ID, critRes.Review.Summary))
			_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), ex)
			r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, "correction_scheduled", fmt.Sprintf("Critic requested changes; starting correction %d/%d (%s)", budget.CorrectionsUsed, budget.MaxCorrections, critRes.Review.Summary))
			if _, trErr := r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, domain.TaskRunning, fmt.Sprintf("correction %d/%d after Critic review", budget.CorrectionsUsed, budget.MaxCorrections)); trErr != nil {
				failTask(ex, domain.TaskFailed, trErr.Error())
				return
			}
			revCopy := critRes.Review
			prompt = buildCorrectionPrompt(t, wsDir, projRules, budget.CorrectionsUsed, snap, ex.Checks, &revCopy, r.redactor)
			continue
		}
		approvedRev = snap.RevisionID

		ex.Status = "completed"
		_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), ex)
		r.tasks.SetRevisionInfo(context.WithoutCancel(taskCtx), t.ID, snap.RevisionID, approvedRev)
		if err := r.recordAcceptanceEvidence(context.WithoutCancel(taskCtx), t, ex.ID, snap.RevisionID, critRes.Review, changedFiles, ex.Checks); err != nil {
			ex.Status = "acceptance_incomplete"
			ex.ErrorMessage = err.Error()
			r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, "acceptance_gate_incomplete", err.Error())
			failTask(ex, domain.TaskFailed, err.Error())
			return
		}
		summary := fmt.Sprintf("Agent %s exited 0; %d file(s) changed in %s (revision %s)", executorName, len(changedFiles), wsDir, snap.RevisionID)
		r.tasks.UpdateWorkspaceInfo(context.WithoutCancel(taskCtx), t.ID, wsDir, branchName, summary, "")
		r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, "completed", summary)
		_, _ = r.tasks.Transition(context.WithoutCancel(taskCtx), t.ID, domain.TaskCompleted, summary)
		return
	}
}

func (r *Runner) resolveExecutor(ctx context.Context, t tasks.Task) (agents.Adapter, bool, error) {
	chosen := strings.TrimSpace(t.AssignedAgent)
	if chosen == "" && t.ProjectID != "" && r.projects != nil {
		if p, err := r.projects.Get(ctx, t.ProjectID); err == nil && strings.TrimSpace(p.PreferredAgent) != "" {
			chosen = strings.TrimSpace(p.PreferredAgent)
		}
	}
	if chosen == "" {
		chosen = strings.TrimSpace(r.cfg.Execution.DefaultExecutor)
	}
	if strings.EqualFold(chosen, "native") {
		if prov, err := r.resolveNativeProvider(ctx, t); err != nil || prov == nil {
			return nil, true, errors.New("native executor requested, but no LLM provider is configured")
		}
		return nil, true, nil
	}
	if chosen != "" && !strings.EqualFold(chosen, "auto") {
		ad, ok := r.agents.Get(chosen)
		if !ok {
			return nil, false, fmt.Errorf("configured executor %q not found", chosen)
		}
		if err := ad.ValidateConfiguration(); err != nil {
			return nil, false, fmt.Errorf("agent %s unavailable: %w", ad.Name(), err)
		}
		return ad, false, nil
	}
	// Auto mode: prefer available external CLI, else seamlessly fall back to Native Executor if LLM is available.
	if ad, ok := r.agents.FirstAvailable(ctx); ok && ad.ValidateConfiguration() == nil {
		return ad, false, nil
	}
	if prov, err := r.resolveNativeProvider(ctx, t); err == nil && prov != nil {
		return nil, true, nil
	}
	return nil, false, errors.New("no available CLI agent adapter or Native LLM executor configured")
}

func (r *Runner) runWriterSubprocess(
	taskCtx context.Context,
	t tasks.Task,
	ex *tasks.Execution,
	ad agents.Adapter,
	wsDir string,
	prompt string,
) (exitCode int, waitErr error, launchErr error) {
	artDir := r.cfg.Storage.ArtifactsDir
	if t.UserID != "" {
		artDir = filepath.Join(artDir, t.UserID)
		_ = os.MkdirAll(artDir, 0o750)
	}
	lastMsgFile := filepath.Join(artDir, fmt.Sprintf("lastmsg-%s.txt", ex.ID))
	spec, err := ad.BuildCommand(agents.LaunchRequest{
		WorkspaceDir: wsDir,
		Prompt:       prompt,
		LastMsgFile:  lastMsgFile,
	})
	if err != nil {
		return -1, nil, fmt.Errorf("build agent command: %w", err)
	}

	userCLIHome := ""
	if t.UserID != "" && r.cfg.Storage.DataDir != "" {
		userCLIHome = filepath.Join(r.cfg.Storage.DataDir, "cli_home", t.UserID)
		_ = os.MkdirAll(userCLIHome, 0o700)
	}

	sbRes, err := security.WrapCommand(security.SandboxSpec{
		Mode:              r.cfg.Execution.SandboxMode,
		AllowUnisolated:   r.cfg.Execution.AllowUnisolated,
		ExplicitTaskAllow: t.AllowUnisolated,
		WorkspaceDir:      wsDir,
		DataDir:           r.cfg.Storage.DataDir,
		ConfigPath:        r.cfgPath,
		ExecID:            ex.ID,
		AllowNetwork:      r.cfg.Execution.AllowNetworkInSandbox,
		DockerImage:       r.cfg.Execution.DockerSandboxImage,
		MaxMemoryMB:       r.cfg.Execution.MaxMemoryMB,
		AllowedEnvVars:    r.cfg.Execution.AllowedEnvVars,
		UserCLIHome:       userCLIHome,
		AllowedHomePaths:  adapterAuthSubpaths(ad.AdapterType()),
	}, spec.Binary, spec.Args)
	if err != nil {
		return -1, nil, fmt.Errorf("sandbox blocked execution: %w", err)
	}
	defer sbRes.Cleanup()

	ex.SandboxType = string(sbRes.Kind)
	ex.CommandSummary = spec.CommandSummary
	if sbRes.WarningMsg != "" {
		r.tasks.RecordEvent(taskCtx, t.ID, ex.ID, "sandbox_warning", sbRes.WarningMsg)
	}

	logPath := filepath.Join(r.cfg.Storage.LogsDir, fmt.Sprintf("exec-%s.log", ex.ID))
	ex.LogPath = logPath
	_ = r.tasks.SaveExecution(taskCtx, *ex)
	r.tasks.RecordEvent(taskCtx, t.ID, ex.ID, "started", fmt.Sprintf("Started %s attempt %d in %s sandbox", ad.Name(), ex.Attempt, sbRes.Kind))

	cmd := exec.CommandContext(taskCtx, sbRes.Binary, sbRes.Args...)
	cmd.Dir = spec.WorkDir
	cmd.Env = sbRes.Env
	oscompat.ConfigureProcessGroup(cmd)
	var treeMu sync.Mutex
	var tree *oscompat.ProcessTree
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			treeMu.Lock()
			t := tree
			fp := ex.ProcessFingerprint
			treeMu.Unlock()
			if fp != "" {
				if chk := security.VerifyProcessIdentity(cmd.Process.Pid, fp); chk == security.IdentityDifferentProcess {
					return fmt.Errorf("refusing kill on pid %d: %s", cmd.Process.Pid, chk)
				}
			}
			if t != nil {
				return t.Kill()
			}
			return oscompat.KillProcessGroup(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if spec.Stdin != "" {
		cmd.Stdin = strings.NewReader(spec.Stdin)
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return -1, nil, fmt.Errorf("open execution log: %w", err)
	}
	defer logFile.Close()

	stdoutPipe, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		return -1, nil, fmt.Errorf("stdout pipe: %w", pipeErr)
	}
	stderrPipe, pipeErr := cmd.StderrPipe()
	if pipeErr != nil {
		return -1, nil, fmt.Errorf("stderr pipe: %w", pipeErr)
	}
	if err := cmd.Start(); err != nil {
		return -1, nil, fmt.Errorf("start subprocess: %w", err)
	}
	attached := oscompat.AttachProcessTree(cmd)
	ex.PID = cmd.Process.Pid
	if fp, fpErr := security.CaptureProcessIdentity(ex.PID); fpErr == nil {
		treeMu.Lock()
		tree = attached
		ex.ProcessFingerprint = fp
		treeMu.Unlock()
	} else {
		treeMu.Lock()
		tree = attached
		treeMu.Unlock()
	}
	defer attached.Release()
	_ = r.tasks.SaveExecution(taskCtx, *ex)

	hbStop := make(chan struct{})
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		defer func() { _ = recover() }()
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-tk.C:
				treeMu.Lock()
				ex.HeartbeatAt = time.Now().UTC().Format(time.RFC3339Nano)
				snapEx := *ex
				treeMu.Unlock()
				_ = r.tasks.SaveExecution(context.WithoutCancel(taskCtx), snapEx)
			}
		}
	}()

	var streamWG sync.WaitGroup
	var logMu sync.Mutex
	const maxLogBytes = 2 * 1024 * 1024
	var writtenBytes int64
	var eventCount int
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
			if parsed, ok := agents.ParseStructuredLine(ad.AdapterType(), line); ok {
				if parsed.SessionID != "" && ex.CLISessionID == "" {
					treeMu.Lock()
					ex.CLISessionID = parsed.SessionID
					treeMu.Unlock()
				}
				if eventCount < 25 && parsed.Summary != "" {
					eventCount++
					r.tasks.RecordEvent(context.WithoutCancel(taskCtx), t.ID, ex.ID, parsed.EventType, parsed.Summary)
				}
			}
			logMu.Unlock()
		}
	}
	streamWG.Add(2)
	go streamReader(stdoutPipe, "out")
	go streamReader(stderrPipe, "err")
	streamWG.Wait()

	waitErr = cmd.Wait()
	close(hbStop)
	<-hbDone

	exitCode = 0
	errCode := ""
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
			errCode = fmt.Sprintf("exit_%d", exitCode)
		} else {
			exitCode = -1
			errCode = "cli_error"
		}
	}
	ex.ExitCode = &exitCode
	r.mu.Lock()
	usgStore := r.usage
	r.mu.Unlock()
	if usgStore != nil && t.UserID != "" {
		var durMS int64
		if started, pErr := time.Parse(time.RFC3339Nano, ex.StartedAt); pErr == nil {
			durMS = time.Since(started).Milliseconds()
		}
		_ = usgStore.RecordEvent(context.WithoutCancel(taskCtx), usage.Event{
			UserID:         t.UserID,
			ProviderPreset: ad.AdapterType(),
			ModelID:        ad.Name(),
			RoleName:       "executor",
			ProjectID:      t.ProjectID,
			TaskID:         t.ID,
			RequestCount:   1,
			LatencyMS:      durMS,
			CostStatus:     "unknown",
			ErrorCode:      errCode,
		})
	}
	return exitCode, waitErr, nil
}

func (r *Runner) prepareWorkspace(ctx context.Context, t tasks.Task) (wsDir string, branchName string, isGitRepo bool, rules string, err error) {
	if t.UserID != "" {
		wsDir = filepath.Join(r.cfg.Storage.WorkspacesDir, t.UserID, t.ID)
		r.mu.Lock()
		qFn := r.storageQuotaFn
		r.mu.Unlock()
		if qFn != nil {
			if _, stErr := os.Stat(wsDir); errors.Is(stErr, os.ErrNotExist) {
				if qErr := qFn(ctx, t.UserID); qErr != nil {
					return "", "", false, "", qErr
				}
			}
		}
	} else {
		wsDir = filepath.Join(r.cfg.Storage.WorkspacesDir, t.ID)
	}
	if mkErr := os.MkdirAll(filepath.Dir(wsDir), 0o750); mkErr != nil {
		return "", "", false, "", mkErr
	}
	branchName = "akes/" + strings.ReplaceAll(t.ID, "_", "-")

	if t.ProjectID != "" && r.projects != nil {
		p, pErr := r.projects.Get(ctx, t.ProjectID)
		if pErr == nil {
			rules = r.projects.EffectiveRules(p)
			if p.LocalPath != "" {
				if _, vErr := r.projects.ValidateUserLocalPath(ctx, p.LocalPath); vErr != nil {
					return "", "", false, rules, vErr
				}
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
			projRules = r.projects.EffectiveRules(p)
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

	// Verify live workspace state matches the Critic-approved revision snapshot (prevents TOCTOU / unreviewed edits).
	expectedRev := t.ApprovedRevisionID
	if expectedRev == "" {
		return "", errors.New("task has no Critic-approved revision; mandatory Critic review must approve before publishing")
	}
	liveSnap, snapErr := r.git.CaptureRevisionSnapshot(ctx, t.WorktreePath, t.BaseCommitSHA, git.DefaultMaxPatchBytes)
	if snapErr != nil {
		return "", fmt.Errorf("verify workspace revision before publish: %w", snapErr)
	}
	if liveSnap.RevisionID != expectedRev {
		r.tasks.SetRevisionInfo(ctx, t.ID, liveSnap.RevisionID, "")
		return "", fmt.Errorf("%w: live=%s verified=%s (workspace modified after verification)", git.ErrRevisionMismatch, liveSnap.RevisionID, expectedRev)
	}
	if r.critic == nil || r.critic.Store() == nil {
		return "", errors.New("cannot publish without Critic review store")
	}
	latestForRev, revErr := r.critic.Store().LatestForRevision(ctx, t.ID, expectedRev)
	if revErr != nil || latestForRev.Decision != review.DecisionApprove || latestForRev.SpecHash != t.SpecHash {
		return "", fmt.Errorf("cannot publish unapproved revision %s (valid Critic approve verdict for current spec_hash required)", expectedRev)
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

func (r *Runner) persistBudget(taskID string, b *AutonomyBudget) {
	if r.tasks == nil || b == nil {
		return
	}
	r.tasks.UpdateBudgetUsage(context.Background(), taskID, b.LLMCallsUsed, b.TokensUsed, b.TokensUnknown, int(b.Elapsed().Seconds()))
}

// RetryReview re-runs deterministic verification and Critic review on an existing blocked workspace
// without re-running the Writer (e.g., after configuring an LLM API key or resolving transient Critic failure).
func (r *Runner) RetryReview(ctx context.Context, taskID string) (tasks.Task, error) {
	t, err := r.tasks.Get(ctx, taskID)
	if err != nil {
		return tasks.Task{}, err
	}
	if t.Status != domain.TaskBlocked {
		return tasks.Task{}, fmt.Errorf("retry review requires blocked task, got %s", t.Status)
	}
	if t.WorktreePath == "" {
		return tasks.Task{}, errors.New("task has no workspace to review")
	}
	if r.critic == nil {
		return tasks.Task{}, errors.New("critic evaluator is not configured")
	}
	if !r.acquireWriterLock(t.WorktreePath) {
		return tasks.Task{}, errors.New("concurrent writer active in workspace")
	}
	defer r.releaseWriterLock(t.WorktreePath)

	isGitRepo := false
	if _, stErr := os.Stat(filepath.Join(t.WorktreePath, ".git")); stErr == nil {
		isGitRepo = true
	}

	if _, err := r.tasks.Transition(ctx, t.ID, domain.TaskVerifying, "re-running verification and Critic review"); err != nil {
		return tasks.Task{}, err
	}

	prevExecs, _ := r.tasks.ListExecutions(ctx, t.ID)
	attempt := len(prevExecs)
	if attempt < 1 {
		attempt = 1
	}
	execID := domain.NewID("exec")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	ex := tasks.Execution{
		ID:           execID,
		TaskID:       t.ID,
		AgentName:    "critic-retry",
		Status:       "verifying",
		Attempt:      attempt,
		WorktreePath: t.WorktreePath,
		HeartbeatAt:  now,
		StartedAt:    now,
	}

	snap, checks, changedFiles, diffPath, scopeViolation, checkFail, detPassed, projRules, touchedTests :=
		r.verifyWorkspace(ctx, t, execID, t.WorktreePath, isGitRepo, 0)
	ex.Checks = checks
	ex.ChangedFiles = changedFiles
	ex.DiffPath = diffPath
	ex.RevisionID = snap.RevisionID
	ex.PatchSHA256 = snap.PatchSHA256
	ex.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)

	if scopeViolation != "" {
		ex.Status = "blocked"
		ex.ErrorMessage = r.redactor.Redact(scopeViolation)
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.SetRevisionInfo(ctx, t.ID, snap.RevisionID, "")
		return r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
	}
	if isGitRepo && len(changedFiles) == 0 {
		ex.Status = "blocked"
		ex.ErrorMessage = "no workspace changes to review"
		_ = r.tasks.SaveExecution(ctx, ex)
		return r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
	}
	if checkFail != "" {
		ex.Status = "checks_failed"
		ex.ErrorMessage = r.redactor.Redact(checkFail)
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.SetRevisionInfo(ctx, t.ID, snap.RevisionID, "")
		return r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
	}

	budget := newAutonomyBudget(t, r.cfg.Execution.MaxLLMCallsPerTask, r.cfg.Execution.MaxTokensPerTask, time.Duration(r.cfg.Execution.TaskTimeoutSeconds)*time.Second)
	critRes, critErr := r.critic.EvaluateAndSave(ctx, review.ReviewInput{
		Task:                t,
		ExecutionID:         ex.ID,
		Snapshot:            snap,
		Checks:              checks,
		TestOrConfigTouched: touchedTests,
		DeterministicPassed: detPassed,
		ProjectRules:        projRules,
	})
	if critErr == nil && r.decisionReviewObserver != nil {
		r.decisionReviewObserver(ctx, t, checks, critRes.Review)
	}
	budget.RecordLLM(critRes.LLMCalls, critRes.Tokens)
	r.persistBudget(t.ID, budget)

	if critErr != nil {
		ex.Checks = append(ex.Checks, tasks.Check{
			Name:    "project_critic",
			Ran:     !errors.Is(critErr, llm.ErrAPIKeyMissing),
			Passed:  false,
			Details: critErr.Error(),
		})
		ex.Status = "review_pending"
		ex.ErrorMessage = r.redactor.Redact(critErr.Error())
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.SetRevisionInfo(ctx, t.ID, snap.RevisionID, "")
		_, _ = r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
		return tasks.Task{}, critErr
	}

	postSnap, postErr := r.captureWorkspaceSnapshot(ctx, t.WorktreePath, t.BaseCommitSHA, isGitRepo)
	if postErr != nil || postSnap.RevisionID != snap.RevisionID {
		ex.Status = "blocked"
		ex.ErrorMessage = "workspace changed during critic review; approval invalidated"
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.SetRevisionInfo(ctx, t.ID, postSnap.RevisionID, "")
		return r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
	}

	critPassed := critRes.Review.Decision == review.DecisionApprove
	ex.Checks = append(ex.Checks, tasks.Check{
		Name:    "project_critic",
		Ran:     true,
		Passed:  critPassed,
		Details: fmt.Sprintf("decision=%s review_id=%s summary=%s", critRes.Review.Decision, critRes.Review.ID, critRes.Review.Summary),
	})
	if !critPassed {
		ex.Status = "changes_requested"
		ex.ErrorMessage = r.redactor.Redact(fmt.Sprintf("critic (%s) %s: %s", critRes.Review.ID, critRes.Review.Decision, critRes.Review.Summary))
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.SetRevisionInfo(ctx, t.ID, snap.RevisionID, "")
		return r.tasks.Transition(ctx, t.ID, domain.TaskBlocked, ex.ErrorMessage)
	}

	ex.Status = "completed"
	_ = r.tasks.SaveExecution(ctx, ex)
	r.tasks.SetRevisionInfo(ctx, t.ID, snap.RevisionID, snap.RevisionID)
	if err := r.recordAcceptanceEvidence(ctx, t, ex.ID, snap.RevisionID, critRes.Review, changedFiles, ex.Checks); err != nil {
		ex.Status = "acceptance_incomplete"
		ex.ErrorMessage = err.Error()
		_ = r.tasks.SaveExecution(ctx, ex)
		r.tasks.RecordEvent(ctx, t.ID, ex.ID, "acceptance_gate_incomplete", err.Error())
		return tasks.Task{}, err
	}
	summary := fmt.Sprintf("Re-review approved %d changed file(s) in %s (revision %s)", len(changedFiles), t.WorktreePath, snap.RevisionID)
	r.tasks.UpdateWorkspaceInfo(ctx, t.ID, t.WorktreePath, t.BranchName, summary, "")
	r.tasks.RecordEvent(ctx, t.ID, ex.ID, "completed", summary)
	return r.tasks.Transition(ctx, t.ID, domain.TaskCompleted, summary)
}

// recordAcceptanceEvidence combines the independent Critic's per-criterion review
// with concrete changed workspace artifacts and saved check results. The agent's
// completion message is never used as evidence.
func (r *Runner) recordAcceptanceEvidence(ctx context.Context, task tasks.Task, executionID, revision string, critic review.StoredReview, changedFiles []string, checks []tasks.Check) error {
	if len(task.AcceptanceCriteria) == 0 {
		return nil
	}
	checkRefs := make([]string, 0, len(checks))
	for _, check := range checks {
		if !check.Ran || !check.Passed {
			return fmt.Errorf("acceptance evidence requires every recorded check to pass (%s)", check.Name)
		}
		checkRefs = append(checkRefs, check.Name)
	}
	if len(changedFiles) == 0 && len(checkRefs) == 0 {
		return errors.New("acceptance evidence requires a changed artifact or a saved check result")
	}
	for i, criterion := range task.AcceptanceCriteria {
		criterionID := tasks.ExtractSpecItemID(criterion)
		if criterionID == "" {
			criterionID = fmt.Sprintf("AC-%02d", i+1)
		}
		var evaluation *review.CriterionEvaluation
		for j := range critic.Criteria {
			if critic.Criteria[j].ID == criterionID {
				evaluation = &critic.Criteria[j]
				break
			}
		}
		if evaluation == nil || evaluation.Status != review.CriterionPassed || strings.TrimSpace(evaluation.Evidence) == "" {
			return fmt.Errorf("acceptance evidence is missing a passing Critic evaluation for %s", criterionID)
		}
		artifactRef := fmt.Sprintf("task_execution:%s; revision:%s; changed_files:%s; checks:%s; critic_review:%s", executionID, revision, strings.Join(changedFiles, ","), strings.Join(checkRefs, ","), critic.ID)
		if _, err := r.tasks.RecordGateEvidence(ctx, tasks.GateEvidence{TaskID: task.ID, CriterionID: criterionID, Gate: "acceptance", Status: "passed", Source: "critic_review_with_execution_artifacts", ArtifactRef: artifactRef, Detail: evaluation.Evidence, RevisionID: revision}); err != nil {
			return err
		}
	}
	return nil
}

func adapterAuthSubpaths(adapterType string) []string {
	switch adapterType {
	case "codex":
		return []string{".codex"}
	case "claude":
		return []string{".claude", ".claude.json"}
	case "opencode":
		return []string{".config/opencode", ".local/share/opencode"}
	case "pi":
		return []string{".pi"}
	case "omp":
		return []string{".omp"}
	case "agy":
		return []string{".gemini", ".config/agy"}
	default:
		return nil
	}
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
