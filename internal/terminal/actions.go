package terminal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

// RiskAssessment describes the server-side safety classification of a host command.
type RiskAssessment struct {
	Level string `json:"level"` // "safe", "medium", "high", "blocked"
	Risks string `json:"risks"`
}

// PendingAction stores an unexecuted risky host command awaiting explicit user approval.
type PendingAction struct {
	ID                  string    `json:"id"`
	UserID              string    `json:"user_id"`
	ConversationID      string    `json:"conversation_id,omitempty"`
	Command             string    `json:"command"`
	Args                []string  `json:"args"`
	Reason              string    `json:"reason"`
	Risk                string    `json:"risk"`
	Risks               string    `json:"risks"`
	ScopeSummary        string    `json:"scope_summary,omitempty"`
	Exclusions          []string  `json:"exclusions,omitempty"`
	AllowAlwaysEligible bool      `json:"allow_always_eligible"`
	AlwaysReason        string    `json:"always_reason,omitempty"`
	Status              string    `json:"status"` // "pending", "approved", "rejected", "expired"
	Output              string    `json:"output,omitempty"`
	ExitCode            int       `json:"exit_code,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// PermissionGrant stores a scoped, policy-bounded approval grant (task, session, or always).
type PermissionGrant struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	ConversationID string    `json:"conversation_id,omitempty"`
	TaskID         string    `json:"task_id,omitempty"`
	GrantMode      string    `json:"grant_mode"` // "once", "task", "session", "always"
	Command        string    `json:"command"`
	AllowedOps     []string  `json:"allowed_ops,omitempty"`
	ScopeSummary   string    `json:"scope_summary,omitempty"`
	Exclusions     []string  `json:"exclusions,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	RevokedAt      string    `json:"revoked_at,omitempty"`
}

// ActionStore manages pending approval-gated host actions in SQLite.
type ActionStore struct {
	db      *sql.DB
	workDir string
	mu      sync.Mutex
	items   map[string]*PendingAction   // in-memory fallback when db is nil
	grants  map[string]*PermissionGrant // in-memory fallback when db is nil
	runner  func(ctx context.Context, workDir, cmd string, args []string) (string, int, error)
}

// SetCommandRunner overrides command execution for isolated testing.
func (s *ActionStore) SetCommandRunner(fn func(ctx context.Context, workDir, cmd string, args []string) (string, int, error)) {
	s.mu.Lock()
	s.runner = fn
	s.mu.Unlock()
}

// NewActionStore creates an ActionStore backed by SQLite and rooted at workDir.
func NewActionStore(db *sql.DB, workDir string) *ActionStore {
	store := &ActionStore{
		db:      db,
		workDir: workDir,
		items:   make(map[string]*PendingAction),
		grants:  make(map[string]*PermissionGrant),
	}
	if db != nil {
		store.ensureSchema()
	}
	return store
}

func (s *ActionStore) ensureSchema() {
	_, _ = s.db.Exec(`CREATE TABLE IF NOT EXISTS terminal_pending_actions (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL DEFAULT '',
		command TEXT NOT NULL,
		args TEXT NOT NULL DEFAULT '[]',
		reason TEXT NOT NULL DEFAULT '',
		risk TEXT NOT NULL,
		risks TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		output TEXT NOT NULL DEFAULT '',
		exit_code INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		resolved_at TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_terminal_pending_actions_user_conv ON terminal_pending_actions(user_id, conversation_id, status);
	CREATE INDEX IF NOT EXISTS idx_terminal_pending_actions_status ON terminal_pending_actions(status, created_at);
	UPDATE terminal_pending_actions
	SET status = 'failed', output = 'Process terminated unexpectedly during server restart.'
	WHERE status = 'executing';
	CREATE TABLE IF NOT EXISTS terminal_permission_grants (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL DEFAULT '',
		task_id TEXT NOT NULL DEFAULT '',
		grant_mode TEXT NOT NULL,
		command TEXT NOT NULL,
		allowed_ops_json TEXT NOT NULL DEFAULT '[]',
		scope_summary TEXT NOT NULL DEFAULT '',
		exclusions_json TEXT NOT NULL DEFAULT '[]',
		created_at TEXT NOT NULL,
		revoked_at TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_terminal_grants_user_conv ON terminal_permission_grants(user_id, conversation_id, grant_mode);`)
}

// normalizeCommandArgs splits a single-string command line when args is empty,
// matching terminal_exec and ensuring ApproveAndRun executes the bare binary name.
func normalizeCommandArgs(cmd string, args []string) (string, []string) {
	cmd = strings.TrimSpace(cmd)
	if len(args) == 0 && strings.Contains(cmd, " ") {
		parts := strings.Fields(cmd)
		if len(parts) > 1 {
			return parts[0], parts[1:]
		}
	}
	return cmd, args
}

// ClassifyCommandRisk classifies a host command into safe, medium, high, or blocked.
func ClassifyCommandRisk(cmd string, args []string) RiskAssessment {
	cmd, args = normalizeCommandArgs(cmd, args)
	if cmd == "" || strings.ContainsAny(cmd, "/\\") {
		return RiskAssessment{Level: "blocked", Risks: "Command must be a bare executable name without path separators."}
	}
	for _, a := range args {
		if strings.ContainsAny(a, "|&;<>$`()\n\r") {
			return RiskAssessment{Level: "blocked", Risks: "Shell metacharacters and command chaining are not allowed."}
		}
	}
	if err := security.InspectExecCommand(cmd, args); err != nil {
		return RiskAssessment{Level: "blocked", Risks: err.Error()}
	}
	if allowed(cmd, args) {
		return RiskAssessment{Level: "safe", Risks: "Read-only diagnostic command."}
	}
	switch cmd {
	case "rm", "rmdir", "shred", "truncate", "dd", "mkfs", "fdisk", "parted":
		return RiskAssessment{Level: "high", Risks: "Irreversible file or disk modification/deletion."}
	case "systemctl", "service", "kill", "pkill", "killall", "reboot", "shutdown":
		return RiskAssessment{Level: "high", Risks: "Modifies running system services or processes."}
	case "mv", "cp", "mkdir", "touch", "chmod", "chown", "tar", "zip", "unzip", "gzip":
		return RiskAssessment{Level: "medium", Risks: "Modifies, moves, archives, or changes permissions on host files."}
	case "apt", "apt-get", "dpkg", "brew", "pip", "npm":
		return RiskAssessment{Level: "high", Risks: "Installs, removes, or alters system packages."}
	case "docker":
		if isAllowedDocker(args) {
			return RiskAssessment{Level: "safe", Risks: "Read-only container inspection."}
		}
		if len(args) > 0 && args[0] == "inspect" {
			return RiskAssessment{Level: "medium", Risks: "Inspects container configuration, environment variables, or mounts. May contain sensitive credentials."}
		}
		return RiskAssessment{Level: "high", Risks: "Modifies, creates, runs, or removes containers or images."}
	default:
		return RiskAssessment{Level: "medium", Risks: "Arbitrary host command outside the read-only diagnostics allowlist."}
	}
}

// CanAlwaysAllow determines whether a command is eligible for a persistent "always" grant.
// High-impact destructive, package, or service-control commands are never eligible.
func CanAlwaysAllow(cmd string, args []string) (bool, string) {
	cmd, args = normalizeCommandArgs(cmd, args)
	risk := ClassifyCommandRisk(cmd, args)
	if risk.Level == "blocked" {
		return false, "Blocked commands cannot be permanently allowed."
	}
	if risk.Level == "safe" {
		return true, ""
	}
	switch cmd {
	case "rm", "rmdir", "shred", "truncate", "dd", "mkfs", "fdisk", "parted",
		"systemctl", "service", "kill", "pkill", "killall", "reboot", "shutdown",
		"apt", "apt-get", "dpkg", "brew", "pip", "npm":
		return false, "High-impact system or destructive commands require per-task or per-session approval."
	case "docker":
		if len(args) == 0 {
			return false, "Unspecified docker command cannot be permanently allowed."
		}
		sub := strings.ToLower(args[0])
		switch sub {
		case "stop", "rm", "rmi", "restart", "inspect", "start", "pause", "unpause":
			return true, ""
		default:
			return false, "Bulk or cluster-wide Docker operations cannot be permanently allowed."
		}
	case "mv", "cp", "mkdir", "touch", "chmod", "chown", "tar", "zip", "unzip", "gzip":
		for _, a := range args {
			if security.IsSensitivePath(a) || a == "/" || strings.HasPrefix(a, "/etc") || strings.HasPrefix(a, "/usr") || strings.HasPrefix(a, "/var") {
				return false, "System path modifications cannot be permanently allowed."
			}
		}
		return true, ""
	default:
		return false, "Arbitrary host commands cannot be permanently allowed."
	}
}

// InferOperationScope derives the bounded operation keys and human-readable scope summary for a command.
func InferOperationScope(cmd string, args []string) ([]string, string) {
	cmd, args = normalizeCommandArgs(cmd, args)
	if cmd == "docker" && len(args) > 0 {
		sub := strings.ToLower(args[0])
		switch sub {
		case "stop", "rm":
			return []string{"stop", "rm"}, "Docker container stop/remove operations"
		case "rmi":
			return []string{"rmi"}, "Docker image removal operations"
		case "inspect":
			return []string{"inspect"}, "Docker container/image inspection"
		default:
			return []string{sub}, "Docker " + sub + " operations"
		}
	}
	return []string{cmd}, "Command: " + cmd
}

// MatchesExclusions reports whether cmd or any arg matches any excluded resource/keyword (case-insensitive).
func MatchesExclusions(cmd string, args []string, exclusions []string) (bool, string) {
	if len(exclusions) == 0 {
		return false, ""
	}
	for _, ex := range exclusions {
		exNorm := strings.ToLower(strings.TrimSpace(ex))
		if exNorm == "" {
			continue
		}
		if strings.Contains(strings.ToLower(cmd), exNorm) {
			return true, ex
		}
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), exNorm) {
				return true, ex
			}
		}
	}
	return false, ""
}

func (s *ActionStore) populateActionPolicyFields(act *PendingAction) {
	if act == nil {
		return
	}
	_, scope := InferOperationScope(act.Command, act.Args)
	if act.ScopeSummary == "" {
		act.ScopeSummary = scope
	}
	eligible, reason := CanAlwaysAllow(act.Command, act.Args)
	act.AllowAlwaysEligible = eligible
	act.AlwaysReason = reason
}

func (s *ActionStore) Create(userID, convID, cmd string, args []string, reason string, risk RiskAssessment) *PendingAction {
	return s.CreateWithExclusions(userID, convID, cmd, args, reason, risk, nil)
}

func (s *ActionStore) CreateWithExclusions(userID, convID, cmd string, args []string, reason string, risk RiskAssessment, exclusions []string) *PendingAction {
	cmd, args = normalizeCommandArgs(cmd, args)
	// Reuse existing pending action for identical command+args in the same conversation to avoid duplicates.
	for _, existing := range s.GetPendingForConversation(userID, convID) {
		if existing.Command == cmd && strings.Join(existing.Args, "\x00") == strings.Join(args, "\x00") && time.Since(existing.CreatedAt) <= 15*time.Minute {
			s.populateActionPolicyFields(existing)
			return existing
		}
	}

	now := time.Now().UTC()
	_, scopeSummary := InferOperationScope(cmd, args)
	eligible, alwaysReason := CanAlwaysAllow(cmd, args)
	act := &PendingAction{
		ID:                  domain.NewID("hact"),
		UserID:              userID,
		ConversationID:      convID,
		Command:             cmd,
		Args:                append([]string(nil), args...),
		Reason:              strings.TrimSpace(reason),
		Risk:                risk.Level,
		Risks:               risk.Risks,
		ScopeSummary:        scopeSummary,
		Exclusions:          append([]string(nil), exclusions...),
		AllowAlwaysEligible: eligible,
		AlwaysReason:        alwaysReason,
		Status:              "pending",
		CreatedAt:           now,
	}
	argsJSON, _ := json.Marshal(act.Args)

	if s.db != nil {
		cutoff := now.Add(-1 * time.Hour).Format(time.RFC3339)
		_, _ = s.db.Exec("UPDATE terminal_pending_actions SET status = 'expired' WHERE status = 'pending' AND created_at < ?", cutoff)
		_, _ = s.db.Exec(`INSERT INTO terminal_pending_actions
			(id, user_id, conversation_id, command, args, reason, risk, risks, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			act.ID, act.UserID, act.ConversationID, act.Command, string(argsJSON), act.Reason, act.Risk, act.Risks, now.Format(time.RFC3339))
		return act
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-1 * time.Hour)
	for _, v := range s.items {
		if v.CreatedAt.Before(cutoff) {
			v.Status = "expired"
		}
	}
	s.items[act.ID] = act
	return act
}

func (s *ActionStore) Get(id string) *PendingAction {
	if s.db != nil {
		row := s.db.QueryRow(`SELECT id, user_id, conversation_id, command, args, reason, risk, risks, status, output, exit_code, created_at
			FROM terminal_pending_actions WHERE id = ?`, id)
		var act PendingAction
		var argsRaw, createdRaw string
		if err := row.Scan(&act.ID, &act.UserID, &act.ConversationID, &act.Command, &argsRaw, &act.Reason, &act.Risk, &act.Risks, &act.Status, &act.Output, &act.ExitCode, &createdRaw); err != nil {
			return nil
		}
		_ = json.Unmarshal([]byte(argsRaw), &act.Args)
		act.CreatedAt, _ = time.Parse(time.RFC3339, createdRaw)
		s.populateActionPolicyFields(&act)
		return &act
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if act, ok := s.items[id]; ok {
		s.populateActionPolicyFields(act)
		return act
	}
	return nil
}

func (s *ActionStore) GetPendingForConversation(userID, convID string) []*PendingAction {
	if s.db != nil {
		rows, err := s.db.Query(`SELECT id, user_id, conversation_id, command, args, reason, risk, risks, status, output, exit_code, created_at
			FROM terminal_pending_actions
			WHERE user_id = ? AND conversation_id = ? AND status = 'pending'
			ORDER BY created_at ASC`, userID, convID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []*PendingAction
		for rows.Next() {
			var act PendingAction
			var argsRaw, createdRaw string
			if err := rows.Scan(&act.ID, &act.UserID, &act.ConversationID, &act.Command, &argsRaw, &act.Reason, &act.Risk, &act.Risks, &act.Status, &act.Output, &act.ExitCode, &createdRaw); err == nil {
				_ = json.Unmarshal([]byte(argsRaw), &act.Args)
				act.CreatedAt, _ = time.Parse(time.RFC3339, createdRaw)
				s.populateActionPolicyFields(&act)
				out = append(out, &act)
			}
		}
		return out
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*PendingAction
	for _, act := range s.items {
		if act.UserID == userID && act.ConversationID == convID && act.Status == "pending" {
			s.populateActionPolicyFields(act)
			out = append(out, act)
		}
	}
	return out
}

func (s *ActionStore) Reject(ctx context.Context, id string) (*PendingAction, error) {
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	if s.db != nil {
		res, err := s.db.ExecContext(ctx, `UPDATE terminal_pending_actions
			SET status = 'rejected', resolved_at = ?
			WHERE id = ? AND user_id = ? AND status = 'pending'`, nowStr, id, userID)
		if err != nil {
			return nil, err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return nil, errors.New("action is not pending or unauthorized")
		}
		return s.Get(id), nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	act, ok := s.items[id]
	if !ok || act.UserID != userID {
		return nil, errors.New("pending action not found")
	}
	if act.Status != "pending" {
		return nil, fmt.Errorf("action is already %s", act.Status)
	}
	act.Status = "rejected"
	return act, nil
}

func (s *ActionStore) ApproveAndRun(ctx context.Context, id string) (*PendingAction, error) {
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	// Fetch to verify ownership and check universal TTL (15 minutes)
	act := s.Get(id)
	if act == nil || act.UserID != userID {
		return nil, errors.New("action is not pending or unauthorized")
	}
	if act.Status != "pending" {
		return nil, fmt.Errorf("action is already %s", act.Status)
	}
	if now.Sub(act.CreatedAt) > 15*time.Minute {
		if s.db != nil {
			_, _ = s.db.ExecContext(ctx, `UPDATE terminal_pending_actions SET status = 'expired', resolved_at = ? WHERE id = ?`, nowStr, id)
		} else {
			s.mu.Lock()
			act.Status = "expired"
			s.mu.Unlock()
		}
		return nil, errors.New("action approval request has expired (> 15 minutes)")
	}

	if s.db != nil {
		// Atomic transition to 'executing' prevents double execution and races
		res, err := s.db.ExecContext(ctx, `UPDATE terminal_pending_actions
			SET status = 'executing', resolved_at = ?
			WHERE id = ? AND user_id = ? AND status = 'pending'`, nowStr, id, userID)
		if err != nil {
			return nil, err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return nil, errors.New("action is not pending or unauthorized")
		}
		act.Status = "executing"
	} else {
		s.mu.Lock()
		if act.Status != "pending" {
			s.mu.Unlock()
			return nil, fmt.Errorf("action is already %s", act.Status)
		}
		act.Status = "executing"
		s.mu.Unlock()
	}

	cmdName, argv := normalizeCommandArgs(act.Command, act.Args)

	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	outText, exitCode, runErr := s.execHostCommand(runCtx, cmdName, argv)
	finalStatus := "completed"
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
			finalStatus = "completed"
		} else if exitCode == 0 {
			exitCode = -1
			finalStatus = "failed"
		} else {
			finalStatus = "failed"
		}
	}
	if finalStatus == "failed" && runErr != nil {
		if strings.TrimSpace(outText) == "" {
			outText = "exec error: " + runErr.Error()
		} else {
			outText += "\nexec error: " + runErr.Error()
		}
	}
	out := security.NewRedactor().Redact(outText)
	if len(out) > 8192 {
		out = out[:8192] + "\n...[truncated]"
	}

	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE terminal_pending_actions
			SET status = ?, output = ?, exit_code = ?
			WHERE id = ?`, finalStatus, out, exitCode, act.ID)
		act.Status = finalStatus
		act.Output = out
		act.ExitCode = exitCode
	} else {
		s.mu.Lock()
		act.Status = finalStatus
		act.Output = out
		act.ExitCode = exitCode
		s.mu.Unlock()
	}
	return act, nil
}

func (s *ActionStore) execHostCommand(ctx context.Context, cmdName string, argv []string) (string, int, error) {
	s.mu.Lock()
	runner := s.runner
	workDir := s.workDir
	s.mu.Unlock()
	if runner != nil {
		return runner(ctx, workDir, cmdName, argv)
	}
	execCmd := exec.CommandContext(ctx, cmdName, argv...)
	if workDir != "" {
		execCmd.Dir = workDir
	}
	execCmd.Env = terminalEnv()
	outBytes, runErr := execCmd.CombinedOutput()
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return string(outBytes), exitCode, runErr
}

// GrantPermission persists a scoped approval grant for task, session, or always mode.
func (s *ActionStore) GrantPermission(ctx context.Context, userID, convID, taskID, grantMode, cmd string, allowedOps []string, scopeSummary string, exclusions []string) (*PermissionGrant, error) {
	if userID == "" || cmd == "" {
		return nil, errors.New("user_id and command are required for permission grant")
	}
	grantMode = strings.ToLower(strings.TrimSpace(grantMode))
	if grantMode != "task" && grantMode != "session" && grantMode != "always" {
		return nil, fmt.Errorf("unsupported grant_mode %q", grantMode)
	}
	g := &PermissionGrant{
		ID:             domain.NewID("pgr"),
		UserID:         userID,
		ConversationID: convID,
		TaskID:         taskID,
		GrantMode:      grantMode,
		Command:        cmd,
		AllowedOps:     append([]string(nil), allowedOps...),
		ScopeSummary:   strings.TrimSpace(scopeSummary),
		Exclusions:     append([]string(nil), exclusions...),
		CreatedAt:      time.Now().UTC(),
	}
	if s.db != nil {
		opsJSON, _ := json.Marshal(g.AllowedOps)
		exJSON, _ := json.Marshal(g.Exclusions)
		_, err := s.db.ExecContext(ctx, `INSERT INTO terminal_permission_grants
			(id, user_id, conversation_id, task_id, grant_mode, command, allowed_ops_json, scope_summary, exclusions_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			g.ID, g.UserID, g.ConversationID, g.TaskID, g.GrantMode, g.Command, string(opsJSON), g.ScopeSummary, string(exJSON), g.CreatedAt.Format(time.RFC3339))
		if err != nil {
			return nil, err
		}
		return g, nil
	}
	s.mu.Lock()
	s.grants[g.ID] = g
	s.mu.Unlock()
	return g, nil
}

// ListActiveGrants returns active grants applicable to userID and convID.
func (s *ActionStore) ListActiveGrants(userID, convID string) []*PermissionGrant {
	if s.db != nil {
		rows, err := s.db.Query(`SELECT id, user_id, conversation_id, task_id, grant_mode, command, allowed_ops_json, scope_summary, exclusions_json, created_at
			FROM terminal_permission_grants
			WHERE user_id = ? AND revoked_at = '' AND (grant_mode = 'always' OR conversation_id = ?)
			ORDER BY created_at DESC`, userID, convID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []*PermissionGrant
		for rows.Next() {
			var g PermissionGrant
			var opsRaw, exRaw, createdRaw string
			if err := rows.Scan(&g.ID, &g.UserID, &g.ConversationID, &g.TaskID, &g.GrantMode, &g.Command, &opsRaw, &g.ScopeSummary, &exRaw, &createdRaw); err == nil {
				_ = json.Unmarshal([]byte(opsRaw), &g.AllowedOps)
				_ = json.Unmarshal([]byte(exRaw), &g.Exclusions)
				g.CreatedAt, _ = time.Parse(time.RFC3339, createdRaw)
				out = append(out, &g)
			}
		}
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*PermissionGrant
	for _, g := range s.grants {
		if g.UserID == userID && g.RevokedAt == "" && (g.GrantMode == "always" || g.ConversationID == convID) {
			out = append(out, g)
		}
	}
	return out
}

// EvaluatePolicyAndGrants checks deterministic exclusions and active scoped grants.
func (s *ActionStore) EvaluatePolicyAndGrants(userID, convID, cmd string, args []string) (blocked bool, matched *PermissionGrant, blockReason string) {
	cmd, args = normalizeCommandArgs(cmd, args)
	grants := s.ListActiveGrants(userID, convID)
	reqOps, _ := InferOperationScope(cmd, args)
	reqOp := ""
	if len(reqOps) > 0 {
		reqOp = reqOps[0]
	}

	// First pass: check all exclusions across active grants so an excluded resource is always protected.
	for _, g := range grants {
		if hit, ex := MatchesExclusions(cmd, args, g.Exclusions); hit {
			return true, nil, fmt.Sprintf("blocked by exclusion %q in grant %s", ex, g.ID)
		}
	}

	// Second pass: find a grant whose command and allowed_ops cover this operation.
	for _, g := range grants {
		if g.Command != cmd {
			continue
		}
		if g.GrantMode == "always" {
			if ok, _ := CanAlwaysAllow(cmd, args); !ok {
				continue
			}
		}
		for _, allowedOp := range g.AllowedOps {
			if allowedOp == reqOp {
				return false, g, ""
			}
		}
	}
	return false, nil, ""
}

// ApproveWithGrant approves and executes a pending action, optionally recording a scoped grant.
func (s *ActionStore) ApproveWithGrant(ctx context.Context, id, grantMode string, exclusions []string) (*PendingAction, *PermissionGrant, error) {
	grantMode = strings.ToLower(strings.TrimSpace(grantMode))
	if grantMode == "" {
		grantMode = "once"
	}
	if grantMode != "once" && grantMode != "task" && grantMode != "session" && grantMode != "always" {
		return nil, nil, fmt.Errorf("invalid grant_mode %q", grantMode)
	}
	act := s.Get(id)
	if act == nil {
		return nil, nil, errors.New("action is not pending or unauthorized")
	}
	if grantMode == "always" {
		if ok, reason := CanAlwaysAllow(act.Command, act.Args); !ok {
			return nil, nil, errors.New(reason)
		}
	}
	mergedExclusions := append([]string(nil), act.Exclusions...)
	for _, ex := range exclusions {
		ex = strings.TrimSpace(ex)
		if ex != "" {
			mergedExclusions = append(mergedExclusions, ex)
		}
	}
	if hit, ex := MatchesExclusions(act.Command, act.Args, mergedExclusions); hit {
		return nil, nil, fmt.Errorf("command targets excluded resource %q", ex)
	}

	approvedAct, err := s.ApproveAndRun(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var grant *PermissionGrant
	if grantMode == "task" || grantMode == "session" || grantMode == "always" {
		ops, scopeSummary := InferOperationScope(approvedAct.Command, approvedAct.Args)
		grant, err = s.GrantPermission(ctx, approvedAct.UserID, approvedAct.ConversationID, "", grantMode, approvedAct.Command, ops, scopeSummary, mergedExclusions)
		if err != nil {
			return approvedAct, nil, err
		}
	}
	return approvedAct, grant, nil
}

// FormatGrantSummaryForContext returns a concise summary of active grants and exclusions for LLM/Decision context.
func (s *ActionStore) FormatGrantSummaryForContext(userID, convID string) string {
	grants := s.ListActiveGrants(userID, convID)
	pending := s.GetPendingForConversation(userID, convID)
	if len(grants) == 0 && len(pending) == 0 {
		return ""
	}
	var b strings.Builder
	if len(grants) > 0 {
		b.WriteString("Active approved scopes:\n")
		for _, g := range grants {
			fmt.Fprintf(&b, "- [%s] %s ops=%v", g.GrantMode, g.Command, g.AllowedOps)
			if len(g.Exclusions) > 0 {
				fmt.Fprintf(&b, " (EXCLUDE: %s)", strings.Join(g.Exclusions, ", "))
			}
			b.WriteByte('\n')
		}
	}
	if len(pending) > 0 {
		b.WriteString("Pending user approvals:\n")
		for _, p := range pending {
			fmt.Fprintf(&b, "- %s: %s %s\n", p.ID, p.Command, strings.Join(p.Args, " "))
		}
	}
	return strings.TrimSpace(b.String())
}

// RegisterActionTool registers terminal_request, which executes safe read-only commands immediately
// and creates an approval-gated confirmation request with risk assessment for mutating/risky commands.
type RiskAdviser func(context.Context, string, []string, string, RiskAssessment)

func RegisterActionTool(reg *tools.Registry, store *ActionStore, mode string, advisers ...RiskAdviser) error {
	if mode == "" {
		mode = "read-only"
	}
	return reg.Register(tools.Tool{
		Name:        "terminal_request",
		Description: "Risk-aware host command tool. Safe read-only diagnostics execute immediately; mutating or risky commands (cleanup, move, delete, service control) are NOT executed immediately — they return a pending approval request with explicit risks for the user to confirm in the UI.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     2 * time.Minute,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string"},
				"args":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"reason":  map[string]any{"type": "string", "description": "Clear explanation for the user of why this command is needed."},
			},
			"required":             []string{"command", "reason"},
			"additionalProperties": false,
		},
		Handler: func(ctx context.Context, args map[string]any) (any, error) {
			if mode == "disabled" {
				return nil, errors.New("terminal execution is disabled")
			}
			cmdName, _ := args["command"].(string)
			argv := stringArgs(args["args"])
			cmdName, argv = normalizeCommandArgs(cmdName, argv)
			reason, _ := args["reason"].(string)

			risk := ClassifyCommandRisk(cmdName, argv)
			if risk.Level == "blocked" {
				if len(advisers) > 0 && advisers[0] != nil {
					advisers[0](ctx, cmdName, argv, reason, risk)
				}
				return nil, fmt.Errorf("blocked by security policy: %s", risk.Risks)
			}
			if len(advisers) > 0 && advisers[0] != nil {
				advisers[0](ctx, cmdName, argv, reason, risk)
			}
			if risk.Level == "safe" || mode == "full-access" {
				pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
				defer cancel()
				cmdLabel := cmdName
				store.mu.Lock()
				hasRunner := store.runner != nil
				store.mu.Unlock()
				if !hasRunner {
					bin, err := exec.LookPath(cmdName)
					if err != nil {
						return nil, fmt.Errorf("command unavailable: %w", err)
					}
					cmdLabel = filepath.Base(bin)
				}
				text, code, runErr := store.execHostCommand(pctx, cmdName, argv)
				if runErr != nil && code == -1 && strings.TrimSpace(text) == "" {
					text = "exec error: " + runErr.Error()
				}
				if len(text) > maxOutput {
					text = text[:maxOutput] + "\n...[truncated]"
				}
				return map[string]any{
					"status":    "completed",
					"risk":      risk.Level,
					"command":   cmdLabel + " " + strings.Join(argv, " "),
					"exit_code": code,
					"output":    text,
				}, nil
			}

			userID := domain.UserIDFromContext(ctx)
			if userID == "" {
				return nil, errors.New("authenticated user_id required for approval-gated host actions")
			}
			convID := domain.ConversationID(ctx)
			if blocked, matchedGrant, blockReason := store.EvaluatePolicyAndGrants(userID, convID, cmdName, argv); blocked {
				return nil, fmt.Errorf("blocked by exclusion policy: %s", blockReason)
			} else if matchedGrant != nil {
				pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				defer cancel()
				text, code, runErr := store.execHostCommand(pctx, cmdName, argv)
				if runErr != nil && code == -1 && strings.TrimSpace(text) == "" {
					text = "exec error: " + runErr.Error()
				}
				text = security.NewRedactor().Redact(text)
				if len(text) > maxOutput {
					text = text[:maxOutput] + "\n...[truncated]"
				}
				return map[string]any{
					"status":            "completed",
					"risk":              risk.Level,
					"approved_by_grant": matchedGrant.ID,
					"grant_mode":        matchedGrant.GrantMode,
					"command":           cmdName + " " + strings.Join(argv, " "),
					"exit_code":         code,
					"output":            text,
				}, nil
			}

			act := store.Create(userID, convID, cmdName, argv, reason, risk)
			return map[string]any{
				"status":                "awaiting_user_approval",
				"action_id":             act.ID,
				"command":               act.Command + " " + strings.Join(act.Args, " "),
				"risk":                  act.Risk,
				"risks":                 act.Risks,
				"reason":                act.Reason,
				"scope_summary":         act.ScopeSummary,
				"exclusions":            act.Exclusions,
				"allow_always_eligible": act.AllowAlwaysEligible,
				"always_reason":         act.AlwaysReason,
				"message":               "Do NOT retry or assume this ran. Explain the command and its risks to the user and wait for their confirmation in the UI.",
			}, nil
		},
	})
}
