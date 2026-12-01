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
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	ConversationID string    `json:"conversation_id,omitempty"`
	Command        string    `json:"command"`
	Args           []string  `json:"args"`
	Reason         string    `json:"reason"`
	Risk           string    `json:"risk"`
	Risks          string    `json:"risks"`
	Status         string    `json:"status"` // "pending", "approved", "rejected", "expired"
	Output         string    `json:"output,omitempty"`
	ExitCode       int       `json:"exit_code,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// ActionStore manages pending approval-gated host actions in SQLite.
type ActionStore struct {
	db      *sql.DB
	workDir string
	mu      sync.Mutex
	items   map[string]*PendingAction // in-memory fallback when db is nil
}

// NewActionStore creates an ActionStore backed by SQLite and rooted at workDir.
func NewActionStore(db *sql.DB, workDir string) *ActionStore {
	store := &ActionStore{
		db:      db,
		workDir: workDir,
		items:   make(map[string]*PendingAction),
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
	WHERE status = 'executing';`)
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

func (s *ActionStore) Create(userID, convID, cmd string, args []string, reason string, risk RiskAssessment) *PendingAction {
	now := time.Now().UTC()
	act := &PendingAction{
		ID:             domain.NewID("hact"),
		UserID:         userID,
		ConversationID: convID,
		Command:        cmd,
		Args:           append([]string(nil), args...),
		Reason:         strings.TrimSpace(reason),
		Risk:           risk.Level,
		Risks:          risk.Risks,
		Status:         "pending",
		CreatedAt:      now,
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
		return &act
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id]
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

	execCmd := exec.CommandContext(runCtx, cmdName, argv...)
	if s.workDir != "" {
		execCmd.Dir = s.workDir
	}
	outBytes, runErr := execCmd.CombinedOutput()
	exitCode := 0
	finalStatus := "completed"
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
			finalStatus = "completed"
		} else {
			exitCode = -1
			finalStatus = "failed"
		}
	}
	outText := string(outBytes)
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
				bin, err := exec.LookPath(cmdName)
				if err != nil {
					return nil, fmt.Errorf("command unavailable: %w", err)
				}
				pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
				defer cancel()
				cmd := exec.CommandContext(pctx, bin, argv...)
				cmd.Dir = store.workDir
				cmd.Env = terminalEnv()
				out, runErr := cmd.CombinedOutput()
				text := string(out)
				if len(text) > maxOutput {
					text = text[:maxOutput] + "\n...[truncated]"
				}
				code := 0
				if runErr != nil {
					var ee *exec.ExitError
					if errors.As(runErr, &ee) {
						code = ee.ExitCode()
					} else {
						code = -1
					}
				}
				return map[string]any{
					"status":    "completed",
					"risk":      risk.Level,
					"command":   filepath.Base(bin) + " " + strings.Join(argv, " "),
					"exit_code": code,
					"output":    text,
				}, nil
			}

			userID := domain.UserIDFromContext(ctx)
			if userID == "" {
				return nil, errors.New("authenticated user_id required for approval-gated host actions")
			}
			convID := domain.ConversationID(ctx)
			act := store.Create(userID, convID, cmdName, argv, reason, risk)
			return map[string]any{
				"status":    "awaiting_user_approval",
				"action_id": act.ID,
				"command":   act.Command + " " + strings.Join(act.Args, " "),
				"risk":      act.Risk,
				"risks":     act.Risks,
				"reason":    act.Reason,
				"message":   "Do NOT retry or assume this ran. Explain the command and its risks to the user and wait for their confirmation in the UI.",
			}, nil
		},
	})
}
