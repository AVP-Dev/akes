package tasks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrTaskNotFound           = errors.New("task not found")
	ErrInvalidTransition      = errors.New("invalid task state transition")
	ErrTaskImmutable          = errors.New("task specification cannot be edited while approved/queued/running")
	ErrConcurrentLimitReached = errors.New("per-user concurrent task limit reached")
)

// AllowedTransitions enforces the server-side task finite state machine.
var AllowedTransitions = map[domain.TaskStatus][]domain.TaskStatus{
	domain.TaskDraft:            {domain.TaskAwaitingApproval, domain.TaskCancelled},
	domain.TaskAwaitingApproval: {domain.TaskApproved, domain.TaskDraft, domain.TaskBlocked, domain.TaskCancelled},
	domain.TaskApproved:         {domain.TaskQueued, domain.TaskAwaitingApproval, domain.TaskCancelled},
	domain.TaskQueued:           {domain.TaskRunning, domain.TaskCancelled, domain.TaskInterrupted},
	domain.TaskRunning:          {domain.TaskVerifying, domain.TaskFailed, domain.TaskBlocked, domain.TaskInterrupted, domain.TaskCancelled},
	domain.TaskVerifying:        {domain.TaskRunning, domain.TaskCompleted, domain.TaskFailed, domain.TaskBlocked, domain.TaskInterrupted, domain.TaskCancelled},
	domain.TaskBlocked:          {domain.TaskDraft, domain.TaskAwaitingApproval, domain.TaskVerifying, domain.TaskCancelled},
	domain.TaskFailed:           {domain.TaskDraft, domain.TaskAwaitingApproval, domain.TaskCancelled},
	domain.TaskInterrupted:      {domain.TaskDraft, domain.TaskAwaitingApproval, domain.TaskCancelled},
	domain.TaskCancelled:        {domain.TaskDraft},
	domain.TaskCompleted:        {},
}

// CanTransition checks whether from -> to is permitted by the state machine.
func CanTransition(from, to domain.TaskStatus) bool {
	for _, next := range AllowedTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// Task models a tracked work item from draft through approval, execution, verification, and publication.
type Task struct {
	ID                 string            `json:"id"`
	UserID             string            `json:"user_id,omitempty"`
	ProjectID          string            `json:"project_id,omitempty"`
	ConversationID     string            `json:"conversation_id,omitempty"`
	ExecutionScopeID   string            `json:"execution_scope_id,omitempty"`
	Title              string            `json:"title"`
	Description        string            `json:"description"`
	Requirements       []string          `json:"requirements,omitempty"`
	Constraints        []string          `json:"constraints,omitempty"`
	ForbiddenActions   []string          `json:"forbidden_actions,omitempty"`
	AcceptanceCriteria []string          `json:"acceptance_criteria,omitempty"`
	AllowedScope       []string          `json:"allowed_scope,omitempty"`
	LinkedDecisions    []string          `json:"linked_decisions,omitempty"`
	SpecHash           string            `json:"spec_hash"`
	BaseCommitSHA      string            `json:"base_commit_sha,omitempty"`
	ApprovedRevisionID string            `json:"approved_revision_id,omitempty"`
	LatestRevisionID   string            `json:"latest_revision_id,omitempty"`
	Status             domain.TaskStatus `json:"status"`
	Priority           int               `json:"priority"`
	AssignedAgent      string            `json:"assigned_agent,omitempty"`
	AllowUnisolated    bool              `json:"allow_unisolated"`
	MaxCorrections     int               `json:"max_corrections"`
	CorrectionCount    int               `json:"correction_count"`
	LLMCallsUsed       int               `json:"llm_calls_used"`
	TokensUsed         int               `json:"tokens_used"`
	TokensUnknown      bool              `json:"tokens_unknown,omitempty"`
	ElapsedSeconds     int               `json:"elapsed_seconds"`
	ApprovalReference  string            `json:"approval_reference,omitempty"`
	WorktreePath       string            `json:"worktree_path,omitempty"`
	BranchName         string            `json:"branch_name,omitempty"`
	PRURL              string            `json:"pr_url,omitempty"`
	Summary            string            `json:"summary,omitempty"`
	CreatedAt          string            `json:"created_at"`
	UpdatedAt          string            `json:"updated_at"`
}

// Execution models a single attempt to execute a task via an external CLI agent or native executor.
type Execution struct {
	ID                 string   `json:"id"`
	TaskID             string   `json:"task_id"`
	AgentName          string   `json:"agent_name"`
	Status             string   `json:"status"`
	Attempt            int      `json:"attempt"`
	PID                int      `json:"pid"`
	ProcessFingerprint string   `json:"process_fingerprint,omitempty"`
	CLISessionID       string   `json:"cli_session_id,omitempty"`
	WorktreePath       string   `json:"worktree_path"`
	SandboxType        string   `json:"sandbox_type"`
	CommandSummary     string   `json:"command_summary"`
	ExitCode           *int     `json:"exit_code,omitempty"`
	ErrorMessage       string   `json:"error_message,omitempty"`
	LogPath            string   `json:"log_path,omitempty"`
	DiffPath           string   `json:"diff_path,omitempty"`
	RevisionID         string   `json:"revision_id,omitempty"`
	PatchSHA256        string   `json:"patch_sha256,omitempty"`
	Checks             []Check  `json:"checks,omitempty"`
	ChangedFiles       []string `json:"changed_files,omitempty"`
	HeartbeatAt        string   `json:"heartbeat_at"`
	StartedAt          string   `json:"started_at"`
	FinishedAt         string   `json:"finished_at,omitempty"`
}

// Check captures an individual verification step run after execution.
type Check struct {
	Name    string `json:"name"`
	Ran     bool   `json:"ran"`
	Passed  bool   `json:"passed"`
	Details string `json:"details"`
}

// Event logs task lifecycle changes.
type Event struct {
	ID          string `json:"id"`
	TaskID      string `json:"task_id"`
	ExecutionID string `json:"execution_id,omitempty"`
	EventType   string `json:"event_type"`
	Message     string `json:"message"`
	CreatedAt   string `json:"created_at"`
}

// DraftInput defines fields for creating or updating a task draft.
type DraftInput struct {
	ProjectID          string
	ConversationID     string
	Title              string
	Description        string
	Requirements       []string
	Constraints        []string
	ForbiddenActions   []string
	AcceptanceCriteria []string
	AllowedScope       []string
	LinkedDecisions    []string
	BaseCommitSHA      string
	Priority           int
	AssignedAgent      string
	AllowUnisolated    bool
	MaxCorrections     int
	MaxCorrectionsSet  bool
}

// Service manages tasks, state transitions, persistent queue claiming, and recovery.
type Service struct {
	store     *storage.Store
	approvals *approvals.Service
	onQueue   func()
	approveMu sync.Mutex
}

func NewService(store *storage.Store, apr *approvals.Service) *Service {
	return &Service{store: store, approvals: apr}
}

func (s *Service) SetQueueNotifier(fn func()) {
	s.onQueue = fn
}

var specIDPrefixRe = regexp.MustCompile(`(?i)^(REQ|AC)-(\d+)(?:\s*[:\-]\s*|\s+)(.+)$`)

// NormalizeSpecItems ensures every requirement or acceptance criterion carries a stable ID
// prefix (e.g., "REQ-01: ..." or "AC-01: ..."), preserving user-supplied IDs when present.
func NormalizeSpecItems(items []string, prefix string) []string {
	prefix = strings.ToUpper(strings.TrimSpace(prefix))
	if prefix == "" {
		prefix = "REQ"
	}
	used := make(map[string]bool)
	parsed := make([]string, 0, len(items))
	for _, raw := range items {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if m := specIDPrefixRe.FindStringSubmatch(item); len(m) == 4 && strings.ToUpper(m[1]) == prefix {
			id := fmt.Sprintf("%s-%s", prefix, m[2])
			if len(m[2]) == 1 {
				id = fmt.Sprintf("%s-0%s", prefix, m[2])
			}
			used[id] = true
			parsed = append(parsed, fmt.Sprintf("%s: %s", id, strings.TrimSpace(m[3])))
		} else {
			parsed = append(parsed, item)
		}
	}
	nextNum := 1
	out := make([]string, 0, len(parsed))
	for _, item := range parsed {
		if m := specIDPrefixRe.FindStringSubmatch(item); len(m) == 4 && strings.ToUpper(m[1]) == prefix {
			out = append(out, item)
			continue
		}
		for {
			candidate := fmt.Sprintf("%s-%02d", prefix, nextNum)
			nextNum++
			if !used[candidate] {
				used[candidate] = true
				out = append(out, fmt.Sprintf("%s: %s", candidate, item))
				break
			}
		}
	}
	return out
}

// ExtractSpecItemID returns the stable ID prefix ("REQ-01", "AC-02") if present.
func ExtractSpecItemID(item string) string {
	if m := specIDPrefixRe.FindStringSubmatch(strings.TrimSpace(item)); len(m) == 4 {
		num := m[2]
		if len(num) == 1 {
			num = "0" + num
		}
		return strings.ToUpper(m[1]) + "-" + num
	}
	return ""
}

// ComputeSpecHash computes a deterministic SHA-256 hash over the core task specification.
func ComputeSpecHash(title, desc string, reqs, cons, crit, scope []string, baseSHA, agent string) string {
	return ComputeDraftSpecHash(DraftInput{
		Title:              title,
		Description:        desc,
		Requirements:       reqs,
		Constraints:        cons,
		AcceptanceCriteria: crit,
		AllowedScope:       scope,
		BaseCommitSHA:      baseSHA,
		AssignedAgent:      agent,
	})
}

// ComputeDraftSpecHash computes a deterministic SHA-256 hash over the immutable task specification.
// AssignedAgent is intentionally excluded so switching executors preserves requirement identity.
func ComputeDraftSpecHash(in DraftInput) string {
	payload, _ := json.Marshal(map[string]any{
		"title":             strings.TrimSpace(in.Title),
		"description":       strings.TrimSpace(in.Description),
		"requirements":      in.Requirements,
		"constraints":       in.Constraints,
		"forbidden_actions": in.ForbiddenActions,
		"criteria":          in.AcceptanceCriteria,
		"scope":             in.AllowedScope,
		"linked_decisions":  in.LinkedDecisions,
		"base_sha":          strings.TrimSpace(in.BaseCommitSHA),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// CreateDraft creates a new task in `draft` status.
func (s *Service) CreateDraft(ctx context.Context, in DraftInput) (Task, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if in.Title == "" || in.Description == "" {
		return Task{}, errors.New("title and description are required")
	}
	if in.Priority <= 0 {
		in.Priority = 100
	}
	maxCorr := in.MaxCorrections
	if !in.MaxCorrectionsSet && maxCorr == 0 {
		maxCorr = 3
	} else if maxCorr < 0 {
		maxCorr = 0
	}
	in.MaxCorrections = maxCorr
	in.Requirements = NormalizeSpecItems(in.Requirements, "REQ")
	in.AcceptanceCriteria = NormalizeSpecItems(in.AcceptanceCriteria, "AC")

	now := time.Now().UTC().Format(time.RFC3339Nano)
	specHash := ComputeDraftSpecHash(in)

	t := Task{
		ID:                 domain.NewID("tsk"),
		ProjectID:          strings.TrimSpace(in.ProjectID),
		ConversationID:     strings.TrimSpace(in.ConversationID),
		ExecutionScopeID:   domain.ExecutionScopeID(ctx),
		Title:              in.Title,
		Description:        in.Description,
		Requirements:       in.Requirements,
		Constraints:        in.Constraints,
		ForbiddenActions:   in.ForbiddenActions,
		AcceptanceCriteria: in.AcceptanceCriteria,
		AllowedScope:       in.AllowedScope,
		LinkedDecisions:    in.LinkedDecisions,
		SpecHash:           specHash,
		BaseCommitSHA:      strings.TrimSpace(in.BaseCommitSHA),
		Status:             domain.TaskDraft,
		Priority:           in.Priority,
		AssignedAgent:      strings.TrimSpace(in.AssignedAgent),
		AllowUnisolated:    in.AllowUnisolated,
		MaxCorrections:     in.MaxCorrections,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	var projParam, convParam any
	if t.ProjectID != "" {
		projParam = t.ProjectID
	}
	if t.ConversationID != "" {
		convParam = t.ConversationID
	}
	allowUniso := 0
	if t.AllowUnisolated {
		allowUniso = 1
	}

	userID := domain.UserIDFromContext(ctx)
	t.UserID = userID
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO tasks(id, user_id, project_id, conversation_id, title, description, requirements_json, constraints_json, forbidden_actions_json, acceptance_criteria_json, allowed_scope_json, linked_decisions_json, spec_hash, base_commit_sha, status, priority, assigned_agent, allow_unisolated, max_corrections, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, userID, projParam, convParam, t.Title, t.Description,
		mustJSON(t.Requirements), mustJSON(t.Constraints), mustJSON(t.ForbiddenActions),
		mustJSON(t.AcceptanceCriteria), mustJSON(t.AllowedScope), mustJSON(t.LinkedDecisions),
		t.SpecHash, t.BaseCommitSHA, string(t.Status), t.Priority, t.AssignedAgent, allowUniso, t.MaxCorrections, t.CreatedAt, t.UpdatedAt,
	); err != nil {
		return Task{}, err
	}
	if t.ExecutionScopeID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_execution_scopes(task_id,user_id,execution_scope_id,created_at) VALUES(?,?,?,?)`, t.ID, userID, t.ExecutionScopeID, now); err != nil {
			return Task{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	s.RecordEvent(ctx, t.ID, "", "created", "Task draft created")
	return t, nil
}

// UpdateDraft edits a draft/awaiting_approval task; changing spec revokes approvals and reverts to draft.
func (s *Service) UpdateDraft(ctx context.Context, id string, in DraftInput) (Task, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	switch cur.Status {
	case domain.TaskDraft, domain.TaskAwaitingApproval, domain.TaskBlocked, domain.TaskFailed, domain.TaskInterrupted:
	default:
		return Task{}, fmt.Errorf("%w: status=%s", ErrTaskImmutable, cur.Status)
	}
	if strings.TrimSpace(in.Title) != "" {
		cur.Title = strings.TrimSpace(in.Title)
	}
	if strings.TrimSpace(in.Description) != "" {
		cur.Description = strings.TrimSpace(in.Description)
	}
	if in.Requirements != nil {
		cur.Requirements = NormalizeSpecItems(in.Requirements, "REQ")
	}
	if in.Constraints != nil {
		cur.Constraints = in.Constraints
	}
	if in.ForbiddenActions != nil {
		cur.ForbiddenActions = in.ForbiddenActions
	}
	if in.AcceptanceCriteria != nil {
		cur.AcceptanceCriteria = NormalizeSpecItems(in.AcceptanceCriteria, "AC")
	}
	if in.AllowedScope != nil {
		cur.AllowedScope = in.AllowedScope
	}
	if in.LinkedDecisions != nil {
		cur.LinkedDecisions = in.LinkedDecisions
	}
	if in.BaseCommitSHA != "" {
		cur.BaseCommitSHA = strings.TrimSpace(in.BaseCommitSHA)
	}
	if in.AssignedAgent != "" {
		cur.AssignedAgent = strings.TrimSpace(in.AssignedAgent)
	}
	if in.Priority > 0 {
		cur.Priority = in.Priority
	}
	if in.MaxCorrectionsSet {
		if in.MaxCorrections < 0 {
			cur.MaxCorrections = 0
		} else {
			cur.MaxCorrections = in.MaxCorrections
		}
	} else if in.MaxCorrections > 0 {
		cur.MaxCorrections = in.MaxCorrections
	}

	newHash := ComputeDraftSpecHash(DraftInput{
		Title:              cur.Title,
		Description:        cur.Description,
		Requirements:       cur.Requirements,
		Constraints:        cur.Constraints,
		ForbiddenActions:   cur.ForbiddenActions,
		AcceptanceCriteria: cur.AcceptanceCriteria,
		AllowedScope:       cur.AllowedScope,
		LinkedDecisions:    cur.LinkedDecisions,
		BaseCommitSHA:      cur.BaseCommitSHA,
		AssignedAgent:      cur.AssignedAgent,
	})
	if newHash != cur.SpecHash && s.approvals != nil {
		_ = s.approvals.RevokeAllForTask(ctx, id)
		cur.ApprovalReference = ""
		cur.ApprovedRevisionID = ""
	}
	if newHash != cur.SpecHash {
		_, _ = s.store.DB().ExecContext(ctx, `DELETE FROM task_gate_evidence WHERE task_id = ?`, id)
	}
	cur.SpecHash = newHash
	cur.Status = domain.TaskDraft
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)

	_, err = s.store.DB().ExecContext(ctx, `
		UPDATE tasks SET title = ?, description = ?, requirements_json = ?, constraints_json = ?, forbidden_actions_json = ?, acceptance_criteria_json = ?, allowed_scope_json = ?, linked_decisions_json = ?, spec_hash = ?, base_commit_sha = ?, assigned_agent = ?, priority = ?, max_corrections = ?, approved_revision_id = ?, status = ?, approval_reference = ?, updated_at = ?
		WHERE id = ?`,
		cur.Title, cur.Description, mustJSON(cur.Requirements), mustJSON(cur.Constraints), mustJSON(cur.ForbiddenActions),
		mustJSON(cur.AcceptanceCriteria), mustJSON(cur.AllowedScope), mustJSON(cur.LinkedDecisions),
		cur.SpecHash, cur.BaseCommitSHA, cur.AssignedAgent, cur.Priority, cur.MaxCorrections, cur.ApprovedRevisionID,
		string(cur.Status), cur.ApprovalReference, cur.UpdatedAt, id,
	)
	if err != nil {
		return Task{}, err
	}
	s.RecordEvent(ctx, id, "", "updated", "Task specification updated (reset to draft)")
	return s.Get(ctx, id)
}

// SwitchExecutor replaces AssignedAgent while preserving SpecHash, worktree/branch, diff/revision,
// open Critic findings, and remaining correction budget. Revokes prior approval so user must approve resume.
func (s *Service) SwitchExecutor(ctx context.Context, id, newAgent string) (Task, error) {
	newAgent = strings.TrimSpace(newAgent)
	if newAgent == "" {
		return Task{}, errors.New("assigned_agent is required")
	}
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	switch cur.Status {
	case domain.TaskDraft, domain.TaskAwaitingApproval, domain.TaskBlocked, domain.TaskFailed, domain.TaskInterrupted:
	default:
		return Task{}, fmt.Errorf("%w: cancel or pause task before switching executor (status=%s)", ErrTaskImmutable, cur.Status)
	}
	if s.approvals != nil {
		_ = s.approvals.RevokeAllForTask(ctx, id)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.store.DB().ExecContext(ctx,
		`UPDATE tasks SET assigned_agent = ?, status = 'awaiting_approval', approval_reference = '', updated_at = ? WHERE id = ?`,
		newAgent, now, id,
	)
	if err != nil {
		return Task{}, err
	}
	s.RecordEvent(ctx, id, "", "executor_switched", fmt.Sprintf("Executor switched from %q to %q (spec, worktree, diff, and budget preserved)", cur.AssignedAgent, newAgent))
	return s.Get(ctx, id)
}

// Transition moves a task from its current status to targetStatus using the server FSM.
func (s *Service) Transition(ctx context.Context, id string, targetStatus domain.TaskStatus, note string) (Task, error) {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var curStr string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, id).Scan(&curStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Task{}, ErrTaskNotFound
		}
		return Task{}, err
	}
	cur := domain.TaskStatus(curStr)
	if !CanTransition(cur, targetStatus) {
		return Task{}, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, cur, targetStatus)
	}
	if targetStatus == domain.TaskCompleted {
		if err := checkAcceptanceTransitionTx(ctx, tx, id); err != nil {
			return Task{}, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`, string(targetStatus), now, id); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	msg := fmt.Sprintf("Status: %s -> %s", cur, targetStatus)
	if note != "" {
		msg += " (" + note + ")"
	}
	s.RecordEvent(ctx, id, "", "transition", msg)
	return s.Get(ctx, id)
}

// RequestApproval moves a draft task to awaiting_approval.
func (s *Service) RequestApproval(ctx context.Context, id string) (Task, error) {
	return s.Transition(ctx, id, domain.TaskAwaitingApproval, "awaiting human approval")
}

// ApproveAndEnqueue atomically grants an EXECUTE approval bound to the current SpecHash and queues the task.
func (s *Service) ApproveAndEnqueue(ctx context.Context, id, grantedBy, note string, allowUnisolated bool) (Task, error) {
	s.approveMu.Lock()
	defer s.approveMu.Unlock()

	cur, err := s.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if cur.Status == domain.TaskDraft {
		cur, err = s.Transition(ctx, id, domain.TaskAwaitingApproval, "auto-submitted for approval")
		if err != nil {
			return Task{}, err
		}
	}
	if cur.Status != domain.TaskAwaitingApproval {
		return Task{}, fmt.Errorf("%w: task must be awaiting_approval, got %s", ErrInvalidTransition, cur.Status)
	}
	if ownerID := domain.UserIDFromContext(ctx); ownerID != "" {
		var maxConc int
		if err := s.store.DB().QueryRowContext(ctx, `SELECT max_concurrent_tasks FROM users WHERE id = ?`, ownerID).Scan(&maxConc); err == nil && maxConc > 0 {
			var activeCnt int
			if err := s.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE user_id = ? AND status IN ('approved','queued','running','verifying')`, ownerID).Scan(&activeCnt); err == nil {
				if activeCnt >= maxConc {
					return Task{}, ErrConcurrentLimitReached
				}
			}
		}
	}

	if allowUnisolated {
		_, _ = s.store.DB().ExecContext(ctx, `UPDATE tasks SET allow_unisolated = 1 WHERE id = ?`, id)
	}

	apr, err := s.approvals.Grant(ctx, cur.ID, cur.SpecHash, cur.ProjectID, domain.AccessExecute, cur.AllowedScope, grantedBy, note)
	if err != nil {
		return Task{}, err
	}
	_, _ = s.store.DB().ExecContext(ctx, `UPDATE tasks SET approval_reference = ? WHERE id = ?`, apr.ID, cur.ID)

	if _, err := s.Transition(ctx, cur.ID, domain.TaskApproved, "approved by "+grantedBy); err != nil {
		return Task{}, err
	}
	queued, err := s.Transition(ctx, cur.ID, domain.TaskQueued, "enqueued for execution")
	if err != nil {
		return Task{}, err
	}
	if s.onQueue != nil {
		s.onQueue()
	}
	return queued, nil
}

// ClaimNextQueued atomically claims the highest-priority queued task so two workers can never double-run it.
func (s *Service) ClaimNextQueued(ctx context.Context) (Task, bool, error) {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var id, ownerID string
	err = tx.QueryRowContext(ctx, `SELECT id, user_id FROM tasks WHERE status = 'queued' ORDER BY priority ASC, created_at ASC LIMIT 1`).Scan(&id, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'running', updated_at = ? WHERE id = ? AND status = 'queued'`, now, id)
	if err != nil {
		return Task{}, false, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return Task{}, false, nil
	}
	if err := tx.Commit(); err != nil {
		return Task{}, false, err
	}
	ownerCtx := domain.WithUser(ctx, &domain.User{ID: ownerID})
	t, err := s.Get(ownerCtx, id)
	if err != nil {
		return Task{}, false, err
	}
	s.RecordEvent(ownerCtx, id, "", "claimed", "Worker atomically claimed task")
	return t, true, nil
}

// RecoverInterrupted marks any in-flight running/verifying tasks and executions from a previous crash as interrupted.
func (s *Service) RecoverInterrupted(ctx context.Context) (int, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT id FROM tasks WHERE status IN ('running', 'verifying')`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()

	for _, id := range ids {
		_, _ = tx.ExecContext(ctx, `UPDATE tasks SET status = 'interrupted', updated_at = ? WHERE id = ?`, now, id)
		_, _ = tx.ExecContext(ctx, `UPDATE task_executions SET status = 'interrupted', error_message = 'process terminated unexpectedly; manual review required before retry', finished_at = ? WHERE task_id = ? AND status = 'running'`, now, id)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.RecordEvent(ctx, id, "", "interrupted", "Recovered stale running state after restart; requires user review")
	}
	return len(ids), nil
}

// Get fetches a task by ID.
func (s *Service) Get(ctx context.Context, id string) (Task, error) {
	var t Task
	var reqJ, conJ, forbJ, criJ, scpJ, decJ string
	userID := domain.UserIDFromContext(ctx)
	var uniso, tokUnknown int
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, user_id, COALESCE(project_id,''), COALESCE(conversation_id,''), COALESCE((SELECT execution_scope_id FROM task_execution_scopes WHERE task_id = tasks.id AND user_id = tasks.user_id),''), title, description,
		       requirements_json, constraints_json, forbidden_actions_json, acceptance_criteria_json, allowed_scope_json, linked_decisions_json,
		       spec_hash, base_commit_sha, approved_revision_id, latest_revision_id, status, priority, assigned_agent, allow_unisolated,
		       max_corrections, correction_count, llm_calls_used, tokens_used, tokens_unknown, elapsed_seconds,
		       approval_reference, worktree_path, branch_name, pr_url, summary, created_at, updated_at
		FROM tasks WHERE id = ? AND user_id = ?`, id, userID,
	).Scan(&t.ID, &t.UserID, &t.ProjectID, &t.ConversationID, &t.ExecutionScopeID, &t.Title, &t.Description,
		&reqJ, &conJ, &forbJ, &criJ, &scpJ, &decJ,
		&t.SpecHash, &t.BaseCommitSHA, &t.ApprovedRevisionID, &t.LatestRevisionID, &t.Status, &t.Priority,
		&t.AssignedAgent, &uniso, &t.MaxCorrections, &t.CorrectionCount, &t.LLMCallsUsed, &t.TokensUsed, &tokUnknown, &t.ElapsedSeconds,
		&t.ApprovalReference, &t.WorktreePath, &t.BranchName, &t.PRURL, &t.Summary, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrTaskNotFound
	}
	if err != nil {
		return Task{}, err
	}
	t.AllowUnisolated = uniso == 1
	t.TokensUnknown = tokUnknown == 1
	_ = json.Unmarshal([]byte(reqJ), &t.Requirements)
	_ = json.Unmarshal([]byte(conJ), &t.Constraints)
	_ = json.Unmarshal([]byte(forbJ), &t.ForbiddenActions)
	_ = json.Unmarshal([]byte(criJ), &t.AcceptanceCriteria)
	_ = json.Unmarshal([]byte(scpJ), &t.AllowedScope)
	_ = json.Unmarshal([]byte(decJ), &t.LinkedDecisions)
	return t, nil
}

// List returns tasks optionally filtered by project or status, scoped to the current user.
func (s *Service) List(ctx context.Context, projectID string, status domain.TaskStatus, limit int) ([]Task, error) {
	if limit <= 0 {
		limit = 50
	}
	userID := domain.UserIDFromContext(ctx)
	where := []string{"user_id = ?"}
	args := []any{userID}
	if projectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, projectID)
	}
	if status != "" {
		where = append(where, "status = ?")
		args = append(args, string(status))
	}
	q := `SELECT id, user_id, COALESCE(project_id,''), COALESCE(conversation_id,''), COALESCE((SELECT execution_scope_id FROM task_execution_scopes WHERE task_id = tasks.id AND user_id = tasks.user_id),''), title, description,
		requirements_json, constraints_json, forbidden_actions_json, acceptance_criteria_json, allowed_scope_json, linked_decisions_json,
		spec_hash, base_commit_sha, approved_revision_id, latest_revision_id, status, priority, assigned_agent, allow_unisolated,
		max_corrections, correction_count, llm_calls_used, tokens_used, tokens_unknown, elapsed_seconds,
		approval_reference, worktree_path, branch_name, pr_url, summary, created_at, updated_at FROM tasks`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.store.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		var reqJ, conJ, forbJ, criJ, scpJ, decJ string
		var uniso, tokUnknown int
		if err := rows.Scan(&t.ID, &t.UserID, &t.ProjectID, &t.ConversationID, &t.ExecutionScopeID, &t.Title, &t.Description,
			&reqJ, &conJ, &forbJ, &criJ, &scpJ, &decJ,
			&t.SpecHash, &t.BaseCommitSHA, &t.ApprovedRevisionID, &t.LatestRevisionID, &t.Status, &t.Priority,
			&t.AssignedAgent, &uniso, &t.MaxCorrections, &t.CorrectionCount, &t.LLMCallsUsed, &t.TokensUsed, &tokUnknown, &t.ElapsedSeconds,
			&t.ApprovalReference, &t.WorktreePath, &t.BranchName, &t.PRURL, &t.Summary, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.AllowUnisolated = uniso == 1
		t.TokensUnknown = tokUnknown == 1
		_ = json.Unmarshal([]byte(reqJ), &t.Requirements)
		_ = json.Unmarshal([]byte(conJ), &t.Constraints)
		_ = json.Unmarshal([]byte(forbJ), &t.ForbiddenActions)
		_ = json.Unmarshal([]byte(criJ), &t.AcceptanceCriteria)
		_ = json.Unmarshal([]byte(scpJ), &t.AllowedScope)
		_ = json.Unmarshal([]byte(decJ), &t.LinkedDecisions)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) UpdateWorkspaceInfo(ctx context.Context, taskID, worktreePath, branchName, summary, prURL string) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.store.DB().ExecContext(ctx,
		`UPDATE tasks SET worktree_path = COALESCE(NULLIF(?,''), worktree_path), branch_name = COALESCE(NULLIF(?,''), branch_name), summary = COALESCE(NULLIF(?,''), summary), pr_url = COALESCE(NULLIF(?,''), pr_url), updated_at = ? WHERE id = ?`,
		worktreePath, branchName, summary, prURL, now, taskID,
	)
}

// SetRevisionInfo updates the latest observed revision ID and optionally sets or clears approved_revision_id.
func (s *Service) SetRevisionInfo(ctx context.Context, taskID, latestRevisionID, approvedRevisionID string) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.store.DB().ExecContext(ctx,
		`UPDATE tasks SET latest_revision_id = ?, approved_revision_id = ?, updated_at = ? WHERE id = ?`,
		latestRevisionID, approvedRevisionID, now, taskID,
	)
}

// SetCorrectionState updates correction_count and max_corrections on the task.
func (s *Service) SetCorrectionState(ctx context.Context, taskID string, correctionCount, maxCorrections int) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if maxCorrections > 0 {
		_, _ = s.store.DB().ExecContext(ctx,
			`UPDATE tasks SET correction_count = ?, max_corrections = ?, updated_at = ? WHERE id = ?`,
			correctionCount, maxCorrections, now, taskID,
		)
		return
	}
	_, _ = s.store.DB().ExecContext(ctx,
		`UPDATE tasks SET correction_count = ?, updated_at = ? WHERE id = ?`,
		correctionCount, now, taskID,
	)
}

// UpdateBudgetUsage persists cumulative Autonomy Budget metrics (LLM calls, tokens, unknown-token flag, elapsed seconds).
func (s *Service) UpdateBudgetUsage(ctx context.Context, taskID string, llmCalls, tokens int, tokensUnknown bool, elapsedSec int) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	unk := 0
	if tokensUnknown {
		unk = 1
	}
	_, _ = s.store.DB().ExecContext(ctx,
		`UPDATE tasks SET llm_calls_used = ?, tokens_used = ?, tokens_unknown = ?, elapsed_seconds = ?, updated_at = ? WHERE id = ?`,
		llmCalls, tokens, unk, elapsedSec, now, taskID,
	)
}

func (s *Service) SaveExecution(ctx context.Context, ex Execution) error {
	var exitVal any = nil
	if ex.ExitCode != nil {
		exitVal = *ex.ExitCode
	}
	var finVal any = nil
	if ex.FinishedAt != "" {
		finVal = ex.FinishedAt
	}
	_, err := s.store.DB().ExecContext(ctx, `
		INSERT INTO task_executions(id, task_id, agent_name, status, attempt, pid, process_fingerprint, cli_session_id, worktree_path, sandbox_type, command_summary, exit_code, error_message, log_path, diff_path, revision_id, patch_sha256, checks_json, changed_files_json, heartbeat_at, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status=excluded.status, pid=excluded.pid, process_fingerprint=excluded.process_fingerprint, cli_session_id=excluded.cli_session_id,
			exit_code=excluded.exit_code, error_message=excluded.error_message,
			diff_path=excluded.diff_path, revision_id=excluded.revision_id, patch_sha256=excluded.patch_sha256,
			checks_json=excluded.checks_json, changed_files_json=excluded.changed_files_json,
			heartbeat_at=excluded.heartbeat_at, finished_at=excluded.finished_at`,
		ex.ID, ex.TaskID, ex.AgentName, ex.Status, ex.Attempt, ex.PID, ex.ProcessFingerprint, ex.CLISessionID,
		ex.WorktreePath, ex.SandboxType,
		ex.CommandSummary, exitVal, ex.ErrorMessage, ex.LogPath, ex.DiffPath, ex.RevisionID, ex.PatchSHA256,
		mustJSON(ex.Checks), mustJSON(ex.ChangedFiles),
		ex.HeartbeatAt, ex.StartedAt, finVal,
	)
	return err
}

func (s *Service) ListExecutions(ctx context.Context, taskID string) ([]Execution, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT e.id, e.task_id, e.agent_name, e.status, e.attempt, e.pid, e.process_fingerprint, e.cli_session_id, e.worktree_path, e.sandbox_type, e.command_summary, e.exit_code, e.error_message, e.log_path, e.diff_path, e.revision_id, e.patch_sha256, e.checks_json, e.changed_files_json, e.heartbeat_at, e.started_at, COALESCE(e.finished_at,'')
		FROM task_executions e
		JOIN tasks t ON t.id = e.task_id
		WHERE e.task_id = ? AND t.user_id = ? ORDER BY e.started_at DESC`, taskID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Execution
	for rows.Next() {
		var ex Execution
		var exitNull sql.NullInt64
		var chkJ, chgJ string
		if err := rows.Scan(&ex.ID, &ex.TaskID, &ex.AgentName, &ex.Status, &ex.Attempt, &ex.PID, &ex.ProcessFingerprint, &ex.CLISessionID, &ex.WorktreePath, &ex.SandboxType,
			&ex.CommandSummary, &exitNull, &ex.ErrorMessage, &ex.LogPath, &ex.DiffPath, &ex.RevisionID, &ex.PatchSHA256, &chkJ, &chgJ, &ex.HeartbeatAt, &ex.StartedAt, &ex.FinishedAt); err != nil {
			return nil, err
		}
		if exitNull.Valid {
			v := int(exitNull.Int64)
			ex.ExitCode = &v
		}
		_ = json.Unmarshal([]byte(chkJ), &ex.Checks)
		_ = json.Unmarshal([]byte(chgJ), &ex.ChangedFiles)
		out = append(out, ex)
	}
	return out, rows.Err()
}

func (s *Service) RecordEvent(ctx context.Context, taskID, execID, eventType, message string) {
	_, _ = s.store.DB().ExecContext(ctx,
		`INSERT INTO task_events(id, task_id, execution_id, event_type, message, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		domain.NewID("tevt"), taskID, execID, eventType, message, time.Now().UTC().Format(time.RFC3339Nano),
	)
}

func (s *Service) ListEvents(ctx context.Context, taskID string) ([]Event, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.store.DB().QueryContext(ctx,
		`SELECT ev.id, ev.task_id, ev.execution_id, ev.event_type, ev.message, ev.created_at
		 FROM task_events ev
		 JOIN tasks t ON t.id = ev.task_id
		 WHERE ev.task_id = ? AND t.user_id = ? ORDER BY ev.rowid ASC`, taskID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TaskID, &e.ExecutionID, &e.EventType, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func mustJSON(v any) string {
	if v == nil {
		return "[]"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}
