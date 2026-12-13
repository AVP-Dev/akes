package terminal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/hostmounts"
	"github.com/AVP-Dev/akes/internal/policy"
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
	ExecutionScopeID    string    `json:"execution_scope_id,omitempty"`
	TaskID              string    `json:"task_id,omitempty"`
	Command             string    `json:"command"`
	Args                []string  `json:"args"`
	Reason              string    `json:"reason"`
	Risk                string    `json:"risk"`
	Risks               string    `json:"risks"`
	ScopeSummary        string    `json:"scope_summary,omitempty"`
	Exclusions          []string  `json:"exclusions,omitempty"`
	AllowAlwaysEligible bool      `json:"allow_always_eligible"`
	AlwaysReason        string    `json:"always_reason,omitempty"`
	SuggestedCommands   []string  `json:"suggested_commands,omitempty"`
	SuggestedRoots      []string  `json:"suggested_resource_roots,omitempty"`
	Status              string    `json:"status"` // "pending", "approved", "rejected", "expired"
	Output              string    `json:"output,omitempty"`
	ExitCode            int       `json:"exit_code,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// PermissionGrant stores a scoped, policy-bounded approval grant (task, session, or always).
type PermissionGrant struct {
	ID               string    `json:"id"`
	UserID           string    `json:"user_id"`
	ConversationID   string    `json:"conversation_id,omitempty"`
	TaskID           string    `json:"task_id,omitempty"`
	ExecutionScopeID string    `json:"execution_scope_id,omitempty"`
	GrantMode        string    `json:"grant_mode"` // "once", "task", "session", "always"
	Command          string    `json:"command"`
	AllowedOps       []string  `json:"allowed_ops,omitempty"`
	AllowedCommands  []string  `json:"allowed_commands,omitempty"`
	ResourceRoots    []string  `json:"resource_roots,omitempty"`
	ScopeSummary     string    `json:"scope_summary,omitempty"`
	Exclusions       []string  `json:"exclusions,omitempty"`
	RiskCeiling      string    `json:"risk_ceiling,omitempty"`
	ExpiresAt        time.Time `json:"expires_at"`
	CreatedAt        time.Time `json:"created_at"`
	RevokedAt        string    `json:"revoked_at,omitempty"`
}

// ActionStore manages pending approval-gated host actions in SQLite.
type ActionStore struct {
	db       *sql.DB
	workDir  string
	mu       sync.Mutex
	items    map[string]*PendingAction   // in-memory fallback when db is nil
	grants   map[string]*PermissionGrant // in-memory fallback when db is nil
	runner   func(ctx context.Context, workDir, cmd string, args []string) (string, int, error)
	policyFn func() *policy.Service
}

// SetCommandRunner overrides command execution for isolated testing.
func (s *ActionStore) SetCommandRunner(fn func(ctx context.Context, workDir, cmd string, args []string) (string, int, error)) {
	s.mu.Lock()
	s.runner = fn
	s.mu.Unlock()
}

func (s *ActionStore) SetPolicyResolver(fn func() *policy.Service) {
	s.mu.Lock()
	s.policyFn = fn
	s.mu.Unlock()
}

func (s *ActionStore) policyService() *policy.Service {
	s.mu.Lock()
	fn := s.policyFn
	s.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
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
		execution_scope_id TEXT NOT NULL DEFAULT '',
		task_id TEXT NOT NULL DEFAULT '',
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
		execution_scope_id TEXT NOT NULL DEFAULT '',
		grant_mode TEXT NOT NULL,
		command TEXT NOT NULL,
		allowed_ops_json TEXT NOT NULL DEFAULT '[]',
		allowed_commands_json TEXT NOT NULL DEFAULT '[]',
		resource_roots_json TEXT NOT NULL DEFAULT '[]',
		scope_summary TEXT NOT NULL DEFAULT '',
		exclusions_json TEXT NOT NULL DEFAULT '[]',
		risk_ceiling TEXT NOT NULL DEFAULT 'medium',
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL DEFAULT '',
		revoked_at TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_terminal_grants_user_conv ON terminal_permission_grants(user_id, conversation_id, grant_mode);
	CREATE INDEX IF NOT EXISTS idx_terminal_actions_scope ON terminal_pending_actions(user_id, execution_scope_id, status);
	CREATE INDEX IF NOT EXISTS idx_terminal_grants_scope ON terminal_permission_grants(user_id, execution_scope_id, grant_mode, revoked_at);
	CREATE INDEX IF NOT EXISTS idx_terminal_grants_task ON terminal_permission_grants(user_id, task_id, grant_mode, revoked_at);`)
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
	switch cmd {
	case "file.read", "file.list", "file.finish":
		return RiskAssessment{Level: "safe", Risks: "Read-only inspection within the current approved task directory."}
	case "file.create", "file.write":
		return RiskAssessment{Level: "medium", Risks: "Creates or changes a regular file within the current approved task directory."}
	case "file.delete":
		return RiskAssessment{Level: "high", Risks: "Deletes one regular file within the current approved task directory."}
	case "file.scope":
		return RiskAssessment{Level: "high", Risks: "Proposes a temporary file-operation scope; no file changes occur until approval."}
	}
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

var scopedFileCommands = map[string]bool{"mkdir": true, "touch": true, "rm": true, "rmdir": true, "cp": true, "mv": true,
	"file.create": true, "file.write": true, "file.read": true, "file.delete": true, "file.list": true, "file.finish": true}

// suggestedPermissionScope creates a visible, conservative default proposal from the pending action.
// It never grants access; the user must approve the displayed commands and roots.
func suggestedPermissionScope(cmd string, args []string, workDir string) ([]string, []string) {
	if cmd == "file.scope" && len(args) >= 2 {
		root := filepath.Clean(args[0])
		commands := append([]string(nil), args[1:]...)
		return commands, []string{root}
	}
	commands := []string{cmd}
	if cmd == "mkdir" || cmd == "touch" {
		commands = []string{"mkdir", "touch"}
	}
	if !scopedFileCommands[cmd] {
		return commands, nil
	}
	paths, err := extractResourcePaths(cmd, args)
	if err != nil || len(paths) == 0 {
		return commands, nil
	}
	var proposed string
	for i, p := range paths {
		abs := p
		if !filepath.IsAbs(abs) {
			base := workDir
			if base == "" {
				base, _ = os.Getwd()
			}
			abs = filepath.Join(base, p)
		}
		abs = filepath.Clean(abs)
		if cmd != "mkdir" || pathExists(abs) {
			abs = filepath.Dir(abs)
		}
		if i == 0 {
			proposed = abs
		} else if proposed != abs {
			return commands, nil
		}
	}
	if proposed == "" || security.IsSensitivePath(proposed) {
		return commands, nil
	}
	return commands, []string{proposed}
}

func pathExists(path string) bool { _, err := os.Lstat(path); return err == nil }

func extractResourcePaths(cmd string, args []string) ([]string, error) {
	if !scopedFileCommands[cmd] {
		return nil, fmt.Errorf("command %q is not eligible for resource-scoped grants", cmd)
	}
	var paths []string
	if strings.HasPrefix(cmd, "file.") {
		if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
			return nil, fmt.Errorf("%s requires exactly one resource path", cmd)
		}
		return []string{args[0]}, nil
	}
	positionalOnly := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if positionalOnly {
			paths = append(paths, a)
			continue
		}
		if a == "--" {
			positionalOnly = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			switch cmd {
			case "mkdir":
				if a == "-m" || a == "--mode" {
					i++
					if i >= len(args) {
						return nil, errors.New("mkdir mode option needs a value")
					}
				} else if a != "-p" && a != "--parents" && a != "-v" && a != "--verbose" && !strings.HasPrefix(a, "--mode=") {
					return nil, fmt.Errorf("unsupported mkdir option %q", a)
				}
			case "touch":
				if a == "-d" || a == "--date" || a == "-t" || a == "--time" {
					i++
					if i >= len(args) {
						return nil, errors.New("touch time option needs a value")
					}
				} else if a != "-a" && a != "-m" && a != "-c" && a != "--no-create" && !strings.HasPrefix(a, "--date=") && !strings.HasPrefix(a, "--time=") {
					return nil, fmt.Errorf("unsupported touch option %q", a)
				}
			default:
				if strings.Trim(a, "-fFirRvdp") != "" {
					return nil, fmt.Errorf("unsupported %s option %q", cmd, a)
				}
			}
			continue
		}
		paths = append(paths, a)
	}
	if cmd == "cp" || cmd == "mv" {
		if len(paths) < 2 {
			return nil, fmt.Errorf("%s requires source and destination paths", cmd)
		}
	}
	return paths, nil
}

func normalizeResourceRoots(roots []string) ([]string, error) {
	if len(roots) > 8 {
		return nil, errors.New("at most 8 resource roots may be granted")
	}
	out := make([]string, 0, len(roots))
	seen := make(map[string]bool)
	for _, raw := range roots {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !filepath.IsAbs(raw) {
			return nil, fmt.Errorf("resource root must be an absolute path: %q", raw)
		}
		clean := filepath.Clean(raw)
		if security.IsSensitivePath(clean) {
			return nil, fmt.Errorf("resource root is a protected sensitive path: %q", clean)
		}
		resolved, err := resolvePathWithoutSymlinks(clean)
		if err != nil {
			return nil, err
		}
		if !seen[resolved] {
			out = append(out, resolved)
			seen[resolved] = true
		}
	}
	if len(out) == 0 {
		return nil, errors.New("resource-scoped permission requires at least one absolute resource root")
	}
	return out, nil
}

func resolvePathWithoutSymlinks(abs string) (string, error) {
	if !filepath.IsAbs(abs) {
		return "", errors.New("resource path must be absolute")
	}
	clean := filepath.Clean(abs)
	vol := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, vol+string(os.PathSeparator))
	current := vol + string(os.PathSeparator)
	for _, part := range strings.Split(rest, string(os.PathSeparator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("inspect resource path: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlink paths are not eligible for scoped grants: %q", current)
		}
	}
	return clean, nil
}

func pathWithinRoots(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func riskRank(level string) int {
	switch level {
	case "safe":
		return 0
	case "medium":
		return 1
	case "high":
		return 2
	default:
		return 3
	}
}

func (s *ActionStore) populateActionPolicyFields(act *PendingAction) {
	if act == nil {
		return
	}
	_, scope := InferOperationScope(act.Command, act.Args)
	if act.Command == "file.scope" {
		commands, roots := suggestedPermissionScope(act.Command, act.Args, s.workDir)
		if len(roots) == 1 {
			scope = "Operations: " + strings.Join(commands, ", ") + "; resource: " + roots[0] + "; expires when this task finishes"
		}
	}
	if act.ScopeSummary == "" {
		act.ScopeSummary = scope
	}
	eligible, reason := CanAlwaysAllow(act.Command, act.Args)
	if act.Command == "file.scope" {
		eligible, reason = false, "Temporary file scopes are limited to the current task."
	}
	act.AllowAlwaysEligible = eligible
	act.AlwaysReason = reason
}

func (s *ActionStore) Create(userID, convID, cmd string, args []string, reason string, risk RiskAssessment) *PendingAction {
	return s.CreateWithExclusions(userID, convID, cmd, args, reason, risk, nil)
}

func (s *ActionStore) CreateWithExclusions(userID, convID, cmd string, args []string, reason string, risk RiskAssessment, exclusions []string) *PendingAction {
	return s.CreateInScope(userID, convID, "", "", cmd, args, reason, risk, exclusions)
}

func (s *ActionStore) CreateInScope(userID, convID, scopeID, taskID, cmd string, args []string, reason string, risk RiskAssessment, exclusions []string) *PendingAction {
	act, _ := s.CreateInScopeChecked(userID, convID, scopeID, taskID, cmd, args, reason, risk, exclusions)
	return act
}

// CreateInScopeChecked persists an approval request before reporting it to the caller.
// Security-sensitive tool handlers must use this form so a failed INSERT never appears pending.
func (s *ActionStore) CreateInScopeChecked(userID, convID, scopeID, taskID, cmd string, args []string, reason string, risk RiskAssessment, exclusions []string) (*PendingAction, error) {
	cmd, args = normalizeCommandArgs(cmd, args)
	// Reuse existing pending action for identical command+args in the same conversation to avoid duplicates.
	for _, existing := range s.GetPendingForConversation(userID, convID) {
		if existing.Command == cmd && strings.Join(existing.Args, "\x00") == strings.Join(args, "\x00") && existing.ExecutionScopeID == scopeID && existing.TaskID == taskID && time.Since(existing.CreatedAt) <= 15*time.Minute {
			s.populateActionPolicyFields(existing)
			return existing, nil
		}
	}

	now := time.Now().UTC()
	_, scopeSummary := InferOperationScope(cmd, args)
	eligible, alwaysReason := CanAlwaysAllow(cmd, args)
	act := &PendingAction{
		ID:                  domain.NewID("hact"),
		UserID:              userID,
		ConversationID:      convID,
		ExecutionScopeID:    scopeID,
		TaskID:              taskID,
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
	act.SuggestedCommands, act.SuggestedRoots = suggestedPermissionScope(cmd, args, s.workDir)
	argsJSON, _ := json.Marshal(act.Args)

	if s.db != nil {
		cutoff := now.Add(-1 * time.Hour).Format(time.RFC3339)
		_, _ = s.db.Exec("UPDATE terminal_pending_actions SET status = 'expired' WHERE status = 'pending' AND created_at < ?", cutoff)
		_, err := s.db.Exec(`INSERT INTO terminal_pending_actions
			(id, user_id, conversation_id, execution_scope_id, task_id, command, args, reason, risk, risks, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			act.ID, act.UserID, act.ConversationID, act.ExecutionScopeID, act.TaskID, act.Command, string(argsJSON), act.Reason, act.Risk, act.Risks, now.Format(time.RFC3339))
		if err != nil {
			return nil, fmt.Errorf("persist pending action: %w", err)
		}
		return act, nil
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
	return act, nil
}

// QueueFSMutation persists a typed filesystem mutation as a pending approval so the standard
// confirmation card is rendered and the existing approve/reject flow (executeScopedFileCommand)
// runs it under os.Root. Used by internal/hostfs for agent-proposed or unapproved fs.* actions.
func (s *ActionStore) QueueFSMutation(ctx context.Context, command string, args []string, reason string) (string, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return "", errors.New("authenticated user_id required for approval-gated host actions")
	}
	cmd, normArgs := normalizeCommandArgs(command, args)
	risk := ClassifyCommandRisk(cmd, normArgs)
	if risk.Level == "blocked" {
		return "", fmt.Errorf("blocked by security policy: %s", risk.Risks)
	}
	act, err := s.CreateInScopeChecked(userID, domain.ConversationID(ctx), domain.ExecutionScopeID(ctx), domain.TaskID(ctx), cmd, normArgs, reason, risk, nil)
	if err != nil {
		return "", err
	}
	return act.ID, nil
}

func (s *ActionStore) Get(id string) *PendingAction {
	if s.db != nil {
		row := s.db.QueryRow(`SELECT id, user_id, conversation_id, execution_scope_id, task_id, command, args, reason, risk, risks, status, output, exit_code, created_at
			FROM terminal_pending_actions WHERE id = ?`, id)
		var act PendingAction
		var argsRaw, createdRaw string
		if err := row.Scan(&act.ID, &act.UserID, &act.ConversationID, &act.ExecutionScopeID, &act.TaskID, &act.Command, &argsRaw, &act.Reason, &act.Risk, &act.Risks, &act.Status, &act.Output, &act.ExitCode, &createdRaw); err != nil {
			return nil
		}
		_ = json.Unmarshal([]byte(argsRaw), &act.Args)
		act.CreatedAt, _ = time.Parse(time.RFC3339, createdRaw)
		s.populateActionPolicyFields(&act)
		act.SuggestedCommands, act.SuggestedRoots = suggestedPermissionScope(act.Command, act.Args, s.workDir)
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
		rows, err := s.db.Query(`SELECT id, user_id, conversation_id, execution_scope_id, task_id, command, args, reason, risk, risks, status, output, exit_code, created_at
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
			if err := rows.Scan(&act.ID, &act.UserID, &act.ConversationID, &act.ExecutionScopeID, &act.TaskID, &act.Command, &argsRaw, &act.Reason, &act.Risk, &act.Risks, &act.Status, &act.Output, &act.ExitCode, &createdRaw); err == nil {
				_ = json.Unmarshal([]byte(argsRaw), &act.Args)
				act.CreatedAt, _ = time.Parse(time.RFC3339, createdRaw)
				s.populateActionPolicyFields(&act)
				act.SuggestedCommands, act.SuggestedRoots = suggestedPermissionScope(act.Command, act.Args, s.workDir)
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
	return s.approveAndRun(ctx, id, nil)
}

// approveAndRunDirectMkdir executes one exact, already-validated mkdir action through os.Root.
// The resource root is the target's existing parent and is never persisted as a reusable grant.
func (s *ActionStore) approveAndRunDirectMkdir(ctx context.Context, id, target string) (*PendingAction, error) {
	act := s.Get(id)
	if act == nil || act.Command != "mkdir" || len(act.Args) != 1 || act.Args[0] != target || !filepath.IsAbs(target) {
		return nil, errors.New("direct mkdir action does not match the authorized target")
	}
	if err := preflightWritableParent(target); err != nil {
		return nil, err
	}
	return s.approveAndRun(ctx, id, []string{filepath.Dir(target)})
}

func preflightWritableParent(target string) error {
	parent := filepath.Dir(filepath.Clean(target))
	info, err := os.Stat(parent)
	if err != nil {
		return fmt.Errorf("target parent is not accessible: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("target parent is not a directory: %s", parent)
	}
	f, err := os.CreateTemp(parent, ".akes-mkdir-preflight-*")
	if err != nil {
		info, _ := os.Stat(parent)
		permInfo := ""
		if info != nil {
			permInfo = fmt.Sprintf(" (owner: %s, mode: %s)", info.Sys(), info.Mode())
		}
		return fmt.Errorf("cannot create directory on the selected target: %s is not writable by the AKES process%s (%v). The mount or directory is owned by another user or has restrictive permissions. To fix this permanently, run one of these commands with an admin account:\n  sudo chown $(whoami) %s\n  sudo chmod u+w %s\nOr create the folder in a writable location instead. Exact manual command if preferred:\n  mkdir -p %s", parent, permInfo, err, parent, parent, target)
	}
	name := f.Name()
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("cannot write to selected target: %w", closeErr)
	}
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("cannot clean up preflight check in selected target: %w", err)
	}
	return nil
}

func humanizeScopedFSExecError(cmd, absPath string, err error) (string, bool) {
	if err == nil || !scopedFileCommands[cmd] {
		return "", false
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EROFS) {
		target := filepath.Dir(filepath.Clean(absPath))
		return fmt.Sprintf("cannot perform %s on %s: target is not writable by the AKES process (%v). Choose a writable location, adjust mount permissions/ownership for the AKES user, or run this exact command manually with an authorized account:\n  %s %s", cmd, target, err, cmd, absPath), true
	}
	return "", false
}
func (s *ActionStore) approveAndRun(ctx context.Context, id string, scopedRoots []string) (*PendingAction, error) {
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

	// Revalidation (TOCTOU): policy/config may have changed since the pending
	// action was created. Re-run the deterministic checks immediately before
	// execution; on refusal do not execute, reject the pending action and audit.
	cmdName0, argv0 := normalizeCommandArgs(act.Command, act.Args)
	if reason := s.revalidateBeforeExec(ctx, act, cmdName0, argv0, scopedRoots); reason != "" {
		s.recordAudit(ctx, "terminal_action_revalidation_denied", act, reason)
		s.rejectPending(ctx, act, "revalidation denied: "+reason)
		return nil, fmt.Errorf("revalidation denied: %s", reason)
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

	var outText string
	var exitCode int
	var runErr error
	if len(scopedRoots) > 0 && scopedFileCommands[cmdName] {
		outText, exitCode, runErr = executeScopedFileCommand(runCtx, cmdName, argv, scopedRoots, s.workDir)
	} else {
		outText, exitCode, runErr = s.execHostCommand(runCtx, cmdName, argv)
	}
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
	if exitCode != 0 && strings.Contains(strings.ToLower(outText), "permission denied") {
		targetHint := ""
		for i := len(argv) - 1; i >= 0; i-- {
			if strings.HasPrefix(argv[i], "/") {
				targetHint = argv[i]
				break
			}
		}
		if targetHint == "" {
			targetHint = "target path"
		}
		outText += "\n\nAKES note: the target appears not writable by the AKES process. Do NOT just tell the user to run commands manually — be proactive: offer to (1) try an alternative writable location, (2) attempt to fix permissions (sudo chown/chmod) with explicit user consent, or (3) provide the exact command. Ask the user which approach they prefer. Full command: " + cmdName + " " + strings.Join(argv, " ")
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

// revalidateBeforeExec re-runs deterministic checks immediately before execution.
// It returns "" when execution may proceed, or a refusal reason otherwise.
// File-scoped approvals already passed grant/root containment at approval time and
// keep the legacy behaviour unless a policy service is configured (then paths are
// re-checked against hard denies); non-file commands require a policy service.
func (s *ActionStore) revalidateBeforeExec(ctx context.Context, act *PendingAction, cmdName string, argv []string, scopedRoots []string) string {
	isScopedFile := len(scopedRoots) > 0 && scopedFileCommands[cmdName]
	if err := security.InspectExecCommand(cmdName, argv); err != nil {
		return err.Error()
	}
	pol := s.policyService()
	if pol == nil {
		if isScopedFile {
			return ""
		}
		return "policy service is not configured"
	}
	impact, _ := policy.ClassifyShellCommand(cmdName, argv)
	var paths []string
	if scopedFileCommands[cmdName] {
		if p, err := extractResourcePaths(cmdName, argv); err == nil {
			paths = p
		}
	} else {
		paths = policy.ExtractShellPaths(cmdName, argv, s.workDir)
	}
	var workspaceRoots []string
	if s.workDir != "" {
		workspaceRoots = []string{s.workDir}
	}
	checkPath := func(p string) string {
		rp := p
		if !filepath.IsAbs(rp) && !strings.HasPrefix(rp, "~") && s.workDir != "" {
			rp = filepath.Join(s.workDir, rp)
		}
		dec := pol.EvaluatePath(ctx, policy.Request{
			Impact: impact, Operation: filepath.Base(cmdName), Path: rp, PathKind: policy.PathMayCreate,
			WorkspaceRoots: workspaceRoots, UserID: act.UserID, ConversationID: act.ConversationID,
			ExecutionScope: act.ExecutionScopeID, TaskID: act.TaskID,
		})
		if dec.Code == policy.CodeDeniedHard || dec.Code == policy.CodeDeniedInvalidPath {
			return policyDenialReason(dec)
		}
		if isScopedFile {
			return ""
		}
		// The user already approved this exact pending action; mode/outside-root
		// denials are superseded by that approval. Only hard denies (handled
		// above) and invalid paths block re-execution.
		_ = dec
		return ""
	}
	for _, p := range paths {
		if reason := checkPath(p); reason != "" {
			return reason
		}
	}
	if len(paths) == 0 && !isScopedFile {
		if reason := checkPath(s.workDir); reason != "" {
			return reason
		}
	}
	// Grant activity: an exclusion in an active grant blocks even after approval.
	if !isScopedFile {
		if blocked, _, blockReason := s.EvaluatePolicyAndGrants(act.UserID, act.ConversationID, cmdName, argv, act.TaskID, act.ExecutionScopeID); blocked {
			return "blocked by exclusion policy: " + blockReason
		}
	}
	return ""
}

func policyDenialReason(d policy.Decision) string {
	if d.Reason != "" {
		return d.Reason
	}
	return string(d.Code)
}

func (s *ActionStore) recordAudit(ctx context.Context, action string, act *PendingAction, reason string) {
	if s.db == nil || act == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{
		"pending_action_id": act.ID, "command": act.Command, "args": act.Args, "reason": reason,
		"conversation_id": act.ConversationID, "execution_scope_id": act.ExecutionScopeID, "task_id": act.TaskID,
	})
	_, _ = s.db.ExecContext(ctx, `INSERT INTO audit_events(id, correlation_id, category, action, actor, user_id, target_type, target_id, outcome, details_json, created_at)
		VALUES (?, ?, 'terminal', ?, ?, ?, 'pending_action', ?, 'denied', ?, ?)`,
		domain.NewID("aud"), domain.CorrelationID(ctx), action, act.UserID, act.UserID, act.ID, string(details), time.Now().UTC().Format(time.RFC3339Nano))
}

func (s *ActionStore) rejectPending(ctx context.Context, act *PendingAction, reason string) {
	if act == nil {
		return
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE terminal_pending_actions SET status='rejected', output=?, resolved_at=? WHERE id=? AND status='pending'`, reason, nowStr, act.ID)
		return
	}
	s.mu.Lock()
	act.Status = "rejected"
	act.Output = reason
	s.mu.Unlock()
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

type GrantRequest struct {
	GrantMode       string
	AllowedCommands []string
	ResourceRoots   []string
	Exclusions      []string
	ExpiryMinutes   int
}

func grantExpiry(mode string, requestedMinutes int, now time.Time) (time.Time, error) {
	defaults := map[string]int{"task": 240, "session": 1440, "always": 43200}
	maxima := map[string]int{"task": 480, "session": 10080, "always": 129600}
	max, ok := maxima[mode]
	if !ok {
		return time.Time{}, fmt.Errorf("unsupported grant_mode %q", mode)
	}
	if requestedMinutes == 0 {
		requestedMinutes = defaults[mode]
	}
	if requestedMinutes < 15 || requestedMinutes > max {
		return time.Time{}, fmt.Errorf("expiry for %s grant must be between 15 and %d minutes", mode, max)
	}
	return now.Add(time.Duration(requestedMinutes) * time.Minute), nil
}

func (s *ActionStore) grantPermission(ctx context.Context, act *PendingAction, req GrantRequest) (*PermissionGrant, error) {
	if act == nil || act.UserID == "" {
		return nil, errors.New("approved action is required for permission grant")
	}
	mode := strings.ToLower(strings.TrimSpace(req.GrantMode))
	if mode == "" || mode == "once" {
		return nil, errors.New("one-time approvals are not persisted as grants")
	}
	if mode != "task" && mode != "session" && mode != "always" {
		return nil, fmt.Errorf("unsupported grant_mode %q", mode)
	}
	if mode == "session" && act.ConversationID == "" {
		return nil, errors.New("session grant requires a conversation")
	}
	if mode == "task" && act.TaskID == "" && act.ExecutionScopeID == "" {
		return nil, errors.New("task grant requires a task ID or bounded execution scope")
	}
	if mode == "always" {
		if ok, reason := CanAlwaysAllow(act.Command, act.Args); !ok {
			return nil, errors.New(reason)
		}
	}
	commands := append([]string(nil), req.AllowedCommands...)
	fileScope := act.Command == "file.scope"
	if fileScope {
		if mode != "task" || act.TaskID == "" && act.ExecutionScopeID == "" {
			return nil, errors.New("temporary file scopes require approval for the current task or execution scope")
		}
		commands = append([]string(nil), act.SuggestedCommands...)
		req.ResourceRoots = append([]string(nil), act.SuggestedRoots...)
	}
	if len(commands) == 0 {
		if !fileScope {
			commands = append(commands, act.Command)
		}
	}
	if len(commands) > 8 {
		return nil, errors.New("at most 8 commands may be included in a grant")
	}
	seen := make(map[string]bool)
	for i, command := range commands {
		command = strings.TrimSpace(command)
		if command == "" || strings.ContainsAny(command, "/\\\x00 \t\n\r") {
			return nil, fmt.Errorf("invalid command in grant: %q", command)
		}
		if ClassifyCommandRisk(command, nil).Level == "blocked" {
			return nil, fmt.Errorf("command %q is blocked by deterministic policy", command)
		}
		if mode == "always" {
			if ok, reason := CanAlwaysAllow(command, nil); !ok {
				return nil, fmt.Errorf("command %q cannot be always allowed: %s", command, reason)
			}
		}
		commands[i] = command
		if seen[command] {
			return nil, fmt.Errorf("duplicate command %q", command)
		}
		seen[command] = true
	}
	if !fileScope && !seen[act.Command] {
		return nil, errors.New("grant must include the approved command")
	}
	riskCeiling := act.Risk
	for _, command := range commands {
		if riskRank(ClassifyCommandRisk(command, nil).Level) > riskRank(riskCeiling) {
			return nil, fmt.Errorf("command %q exceeds approved risk ceiling %q", command, riskCeiling)
		}
		if scopedFileCommands[command] && !scopedFileCommands[act.Command] && !fileScope {
			return nil, errors.New("file commands cannot be added to a non-file operation grant")
		}
		if !scopedFileCommands[command] && len(commands) > 1 {
			return nil, errors.New("multi-command grants are limited to supported file operations")
		}
	}
	if fileScope {
		riskCeiling = "safe"
		for _, command := range commands {
			if riskRank(ClassifyCommandRisk(command, nil).Level) > riskRank(riskCeiling) {
				riskCeiling = ClassifyCommandRisk(command, nil).Level
			}
		}
	}
	var roots []string
	var err error
	if len(req.ResourceRoots) > 0 {
		roots, err = normalizeResourceRoots(req.ResourceRoots)
		if err != nil {
			return nil, err
		}
	}
	for _, command := range commands {
		if scopedFileCommands[command] && len(roots) == 0 {
			return nil, errors.New("file operation grants require an explicit resource root")
		}
		if !scopedFileCommands[command] && len(roots) > 0 {
			return nil, errors.New("resource roots are only valid for supported file operations")
		}
	}
	if fileScope {
		tempDir, tempErr := conversationTempDir()
		if tempErr != nil || len(act.Args) < 2 || len(roots) != 1 || roots[0] != filepath.Clean(act.Args[0]) || filepath.Dir(roots[0]) != tempDir {
			return nil, errors.New("temporary file scope must use its generated task directory")
		}
		planSet := make(map[string]bool)
		for _, command := range act.SuggestedCommands {
			planSet[command] = true
		}
		for _, command := range commands {
			if !planSet[command] {
				return nil, errors.New("file scope exceeds the proposed operation plan")
			}
		}
	} else if scopedFileCommands[act.Command] {
		paths, pathErr := extractResourcePaths(act.Command, act.Args)
		if pathErr != nil {
			return nil, pathErr
		}
		if !pathsWithinRoots(paths, roots, s.workDir) {
			return nil, errors.New("approved action is outside the proposed resource roots")
		}
	}
	exclusions := make([]string, 0, len(req.Exclusions))
	if len(req.Exclusions) > 32 {
		return nil, errors.New("at most 32 exclusions may be added")
	}
	for _, ex := range req.Exclusions {
		ex = strings.TrimSpace(ex)
		if ex != "" {
			exclusions = append(exclusions, ex)
		}
	}
	if hit, ex := MatchesExclusions(act.Command, act.Args, exclusions); hit {
		return nil, fmt.Errorf("approved command targets excluded resource %q", ex)
	}
	expires, err := grantExpiry(mode, req.ExpiryMinutes, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	ops := make([]string, 0)
	for _, command := range commands {
		cmdOps := []string{command}
		if command == act.Command {
			cmdOps, _ = InferOperationScope(command, act.Args)
		}
		for _, op := range cmdOps {
			ops = append(ops, command+":"+op)
		}
	}
	var summary strings.Builder
	fmt.Fprintf(&summary, "commands=%s", strings.Join(commands, ", "))
	if len(roots) > 0 {
		fmt.Fprintf(&summary, "; resources=%s", strings.Join(roots, ", "))
	}
	g := &PermissionGrant{
		ID: domain.NewID("pgr"), UserID: act.UserID, ConversationID: act.ConversationID,
		TaskID: act.TaskID, ExecutionScopeID: act.ExecutionScopeID, GrantMode: mode,
		Command: act.Command, AllowedOps: ops, AllowedCommands: commands, ResourceRoots: roots,
		ScopeSummary: summary.String(), Exclusions: exclusions, RiskCeiling: riskCeiling,
		CreatedAt: time.Now().UTC(), ExpiresAt: expires,
	}
	if mode == "task" && g.TaskID != "" && s.db != nil {
		var status string
		if err := s.db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=? AND user_id=?`, g.TaskID, g.UserID).Scan(&status); err != nil {
			return nil, errors.New("task grant must reference an existing task owned by this user")
		}
		if status == "completed" || status == "cancelled" || status == "failed" || status == "interrupted" {
			return nil, errors.New("cannot grant permissions for a terminal task")
		}
	}
	return g, nil
}

func (s *ActionStore) persistPermissionGrant(ctx context.Context, g *PermissionGrant) error {
	if g == nil {
		return errors.New("permission grant is required")
	}
	if s.db != nil {
		opsJSON, _ := json.Marshal(g.AllowedOps)
		commandsJSON, _ := json.Marshal(g.AllowedCommands)
		rootsJSON, _ := json.Marshal(g.ResourceRoots)
		exJSON, _ := json.Marshal(g.Exclusions)
		_, err := s.db.ExecContext(ctx, `INSERT INTO terminal_permission_grants
			(id,user_id,conversation_id,task_id,execution_scope_id,grant_mode,command,allowed_ops_json,allowed_commands_json,resource_roots_json,scope_summary,exclusions_json,risk_ceiling,created_at,expires_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, g.ID, g.UserID, g.ConversationID, g.TaskID, g.ExecutionScopeID, g.GrantMode, g.Command, string(opsJSON), string(commandsJSON), string(rootsJSON), g.ScopeSummary, string(exJSON), g.RiskCeiling, g.CreatedAt.Format(time.RFC3339Nano), g.ExpiresAt.Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
	} else {
		s.mu.Lock()
		s.grants[g.ID] = g
		s.mu.Unlock()
	}
	return nil
}

func pathsWithinRoots(paths, roots []string, workDir string) bool {
	if len(paths) == 0 || len(roots) == 0 {
		return false
	}
	for _, raw := range paths {
		abs := raw
		if !filepath.IsAbs(abs) {
			base := workDir
			if base == "" {
				base, _ = os.Getwd()
			}
			abs = filepath.Join(base, raw)
		}
		resolved, err := resolvePathWithoutSymlinks(filepath.Clean(abs))
		if err != nil || !pathWithinRoots(resolved, roots) {
			return false
		}
	}
	return true
}

// ListActiveGrants filters by grant mode, identity, and expiration. Optional identities are taskID and executionScopeID.
func (s *ActionStore) ListActiveGrants(userID, convID string, identities ...string) []*PermissionGrant {
	taskID, scopeID := "", ""
	if len(identities) > 0 {
		taskID = identities[0]
	}
	if len(identities) > 1 {
		scopeID = identities[1]
	}
	now := time.Now().UTC()
	if s.db != nil {
		rows, err := s.db.Query(`SELECT g.id,g.user_id,g.conversation_id,g.task_id,g.execution_scope_id,g.grant_mode,g.command,g.allowed_ops_json,g.allowed_commands_json,g.resource_roots_json,g.scope_summary,g.exclusions_json,g.risk_ceiling,g.created_at,g.expires_at
			FROM terminal_permission_grants g
			WHERE g.user_id=? AND g.revoked_at='' AND g.expires_at>? AND (
			  g.grant_mode='always' OR (g.grant_mode='session' AND g.conversation_id=?) OR
			  (g.grant_mode='task' AND ((g.task_id<>'' AND g.task_id=?) OR (g.task_id='' AND g.execution_scope_id<>'' AND g.execution_scope_id=?)))
			)
			ORDER BY g.created_at DESC`, userID, now.Format(time.RFC3339Nano), convID, taskID, scopeID)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []*PermissionGrant
		for rows.Next() {
			var g PermissionGrant
			var opsRaw, cmdsRaw, rootsRaw, exRaw, createdRaw, expiresRaw string
			if err := rows.Scan(&g.ID, &g.UserID, &g.ConversationID, &g.TaskID, &g.ExecutionScopeID, &g.GrantMode, &g.Command, &opsRaw, &cmdsRaw, &rootsRaw, &g.ScopeSummary, &exRaw, &g.RiskCeiling, &createdRaw, &expiresRaw); err == nil {
				_ = json.Unmarshal([]byte(opsRaw), &g.AllowedOps)
				_ = json.Unmarshal([]byte(cmdsRaw), &g.AllowedCommands)
				_ = json.Unmarshal([]byte(rootsRaw), &g.ResourceRoots)
				_ = json.Unmarshal([]byte(exRaw), &g.Exclusions)
				g.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
				g.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expiresRaw)
				out = append(out, &g)
			}
		}
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*PermissionGrant
	for _, g := range s.grants {
		if g.UserID != userID || g.RevokedAt != "" || !g.ExpiresAt.After(now) {
			continue
		}
		if g.GrantMode == "always" || (g.GrantMode == "session" && g.ConversationID == convID) || (g.GrantMode == "task" && ((g.TaskID != "" && g.TaskID == taskID) || (g.TaskID == "" && g.ExecutionScopeID == scopeID))) {
			out = append(out, g)
		}
	}
	return out
}

func (s *ActionStore) HasActiveFileScope(ctx context.Context) bool {
	for _, grant := range s.ListActiveGrants(domain.UserIDFromContext(ctx), domain.ConversationID(ctx), domain.TaskID(ctx), domain.ExecutionScopeID(ctx)) {
		if grant.GrantMode == "task" && contains(grant.AllowedCommands, "file.finish") && len(grant.ResourceRoots) == 1 {
			return true
		}
	}
	return false
}

// EvaluatePolicyAndGrants applies exclusions, expiration, risk, operation, and canonical resource scope checks.
func (s *ActionStore) EvaluatePolicyAndGrants(userID, convID, cmd string, args []string, identities ...string) (blocked bool, matched *PermissionGrant, blockReason string) {
	cmd, args = normalizeCommandArgs(cmd, args)
	taskID, scopeID := "", ""
	if len(identities) > 0 {
		taskID = identities[0]
	}
	if len(identities) > 1 {
		scopeID = identities[1]
	}
	grants := s.ListActiveGrants(userID, convID, taskID, scopeID)
	reqOps, _ := InferOperationScope(cmd, args)
	reqOp := cmd
	if len(reqOps) > 0 {
		reqOp = reqOps[0]
	}
	for _, g := range grants {
		if hit, ex := MatchesExclusions(cmd, args, g.Exclusions); hit {
			return true, nil, fmt.Sprintf("blocked by exclusion %q in grant %s", ex, g.ID)
		}
	}
	for _, g := range grants {
		if !contains(g.AllowedCommands, cmd) || riskRank(ClassifyCommandRisk(cmd, args).Level) > riskRank(g.RiskCeiling) {
			continue
		}
		if g.GrantMode == "always" {
			if ok, _ := CanAlwaysAllow(cmd, args); !ok {
				continue
			}
		}
		if scopedFileCommands[cmd] && !pathsWithinRootsMustResolve(args, cmd, g.ResourceRoots, s.workDir) {
			continue
		}
		allowed := false
		for _, allowedOp := range g.AllowedOps {
			if allowedOp == cmd+":"+reqOp || allowedOp == reqOp {
				allowed = true
				break
			}
		}
		if allowed {
			return false, g, ""
		}
	}
	return false, nil, ""
}

func pathsWithinRootsMustResolve(args []string, cmd string, roots []string, workDir string) bool {
	paths, err := extractResourcePaths(cmd, args)
	return err == nil && pathsWithinRoots(paths, roots, workDir)
}

func contains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// ApproveWithGrant preserves the legacy narrow request shape; richer scopes use ApproveWithScope.
func (s *ActionStore) ApproveWithGrant(ctx context.Context, id, grantMode string, exclusions []string) (*PendingAction, *PermissionGrant, error) {
	act := s.Get(id)
	if act == nil {
		return nil, nil, errors.New("action is not pending or unauthorized")
	}
	commands, roots := suggestedPermissionScope(act.Command, act.Args, s.workDir)
	return s.ApproveWithScope(ctx, id, GrantRequest{GrantMode: grantMode, AllowedCommands: commands, ResourceRoots: roots, Exclusions: exclusions})
}

func (s *ActionStore) ApproveWithScope(ctx context.Context, id string, req GrantRequest) (*PendingAction, *PermissionGrant, error) {
	mode := strings.ToLower(strings.TrimSpace(req.GrantMode))
	if mode == "" {
		mode = "once"
	}
	req.GrantMode = mode
	if mode != "once" && mode != "task" && mode != "session" && mode != "always" {
		return nil, nil, fmt.Errorf("invalid grant_mode %q", mode)
	}
	act := s.Get(id)
	if act == nil || act.UserID != domain.UserIDFromContext(ctx) {
		return nil, nil, errors.New("action is not pending or unauthorized")
	}
	if act.Command == "file.scope" && mode != "task" {
		return nil, nil, errors.New("temporary file scopes must be approved for this task")
	}
	merged := append(append([]string(nil), act.Exclusions...), req.Exclusions...)
	req.Exclusions = merged
	if hit, ex := MatchesExclusions(act.Command, act.Args, merged); hit {
		return nil, nil, fmt.Errorf("command targets excluded resource %q", ex)
	}
	if mode != "once" {
		if mode == "always" {
			if ok, reason := CanAlwaysAllow(act.Command, act.Args); !ok {
				return nil, nil, errors.New(reason)
			}
		}
		if _, err := grantExpiry(mode, req.ExpiryMinutes, time.Now().UTC()); err != nil {
			return nil, nil, err
		}
		if len(req.AllowedCommands) == 0 {
			req.AllowedCommands = append([]string(nil), act.SuggestedCommands...)
		}
		if len(req.ResourceRoots) == 0 {
			req.ResourceRoots = append([]string(nil), act.SuggestedRoots...)
		}
	}
	var grant *PermissionGrant
	var err error
	if mode != "once" {
		grant, err = s.grantPermission(ctx, act, req)
		if err != nil {
			return nil, nil, err
		}
	}
	if act.Command == "file.scope" {
		if grant == nil {
			return nil, nil, errors.New("task scope grant is required")
		}
		root := grant.ResourceRoots[0]
		if err := createApprovedTempRoot(root); err != nil {
			return nil, nil, err
		}
		grant.CreatedAt = time.Now().UTC()
		grant.ExpiresAt, err = grantExpiry(mode, req.ExpiryMinutes, grant.CreatedAt)
		if err == nil {
			err = s.persistPermissionGrant(ctx, grant)
		}
		if err != nil {
			_ = os.Remove(root)
			s.revokeGrantByID(ctx, grant.ID)
			return nil, nil, err
		}
		if s.db != nil {
			res, updateErr := s.db.ExecContext(ctx, `UPDATE terminal_pending_actions SET status='completed', output=?, exit_code=0, resolved_at=? WHERE id=? AND user_id=? AND status='pending'`, "Approved temporary file scope; directory created without running a shell command.", time.Now().UTC().Format(time.RFC3339Nano), id, domain.UserIDFromContext(ctx))
			if updateErr != nil {
				_ = os.Remove(root)
				s.revokeGrantByID(ctx, grant.ID)
				return nil, nil, updateErr
			}
			if n, _ := res.RowsAffected(); n == 0 {
				_ = os.Remove(root)
				s.revokeGrantByID(ctx, grant.ID)
				return nil, nil, errors.New("action is no longer pending")
			}
		} else {
			s.mu.Lock()
			if act.Status != "pending" {
				s.mu.Unlock()
				_ = os.Remove(root)
				s.revokeGrantByID(ctx, grant.ID)
				return nil, nil, errors.New("action is no longer pending")
			}
			act.Status, act.ExitCode, act.Output = "completed", 0, "Approved temporary file scope; directory created without running a shell command."
			s.mu.Unlock()
		}
		act.Status, act.ExitCode, act.Output = "completed", 0, "Approved temporary file scope; directory created without running a shell command."
		return act, grant, nil
	}
	var roots []string
	if grant != nil {
		roots = grant.ResourceRoots
	}
	approved, err := s.approveAndRun(ctx, id, roots)
	if err != nil {
		return nil, nil, err
	}
	if mode == "once" || approved.ExitCode != 0 {
		return approved, nil, nil
	}
	grant.CreatedAt = time.Now().UTC()
	grant.ExpiresAt, err = grantExpiry(mode, req.ExpiryMinutes, grant.CreatedAt)
	if err != nil {
		return approved, nil, err
	}
	if err = s.persistPermissionGrant(ctx, grant); err != nil {
		return approved, nil, err
	}
	return approved, grant, nil
}

func (s *ActionStore) revokeGrantByID(ctx context.Context, id string) {
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE terminal_permission_grants SET revoked_at=? WHERE id=? AND revoked_at=''`, time.Now().UTC().Format(time.RFC3339Nano), id)
		return
	}
	s.mu.Lock()
	if grant := s.grants[id]; grant != nil {
		grant.RevokedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	s.mu.Unlock()
}

func createApprovedTempRoot(rootPath string) error {
	rootPath = filepath.Clean(rootPath)
	parent, err := conversationTempDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(rootPath) || filepath.Dir(rootPath) != parent || security.IsSensitivePath(rootPath) {
		return errors.New("temporary file root failed policy validation")
	}
	parentRoot, err := security.OpenRootNoFollow(parent)
	if err != nil {
		return fmt.Errorf("open temporary directory safely: %w", err)
	}
	defer parentRoot.Close()
	if err = parentRoot.Mkdir(filepath.Base(rootPath), 0o700); err != nil {
		return err
	}
	return nil
}

// CloseExecutionScope revokes ordinary-chat task grants when their agent loop finishes.
// Pending approvals keep the scope alive so the approval continuation can resume it.
func (s *ActionStore) CloseExecutionScope(scopeID string) {
	if scopeID == "" {
		return
	}
	if s.db != nil {
		var pending int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM terminal_pending_actions WHERE execution_scope_id=? AND status='pending'`, scopeID).Scan(&pending); err != nil || pending > 0 {
			return
		}
		_, _ = s.db.Exec(`UPDATE terminal_permission_grants SET revoked_at=? WHERE execution_scope_id=? AND task_id='' AND grant_mode='task' AND revoked_at=''`, time.Now().UTC().Format(time.RFC3339Nano), scopeID)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, act := range s.items {
		if act.ExecutionScopeID == scopeID && act.Status == "pending" {
			return
		}
	}
	for _, g := range s.grants {
		if g.ExecutionScopeID == scopeID && g.TaskID == "" && g.GrantMode == "task" && g.RevokedAt == "" {
			g.RevokedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
	}
}

func (s *ActionStore) RevokeTaskGrants(taskID string) {
	if taskID == "" {
		return
	}
	if s.db != nil {
		_, _ = s.db.Exec(`UPDATE terminal_permission_grants SET revoked_at=? WHERE task_id=? AND grant_mode='task' AND revoked_at=''`, time.Now().UTC().Format(time.RFC3339Nano), taskID)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.grants {
		if g.TaskID == taskID && g.GrantMode == "task" && g.RevokedAt == "" {
			g.RevokedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
	}
}

// FormatGrantSummaryForContext returns a concise summary of active grants and exclusions for LLM/Decision context.
func (s *ActionStore) FormatGrantSummaryForContext(userID, convID string, identities ...string) string {
	grants := s.ListActiveGrants(userID, convID, identities...)
	pending := s.GetPendingForConversation(userID, convID)
	if len(grants) == 0 && len(pending) == 0 {
		return ""
	}
	var b strings.Builder
	if len(grants) > 0 {
		b.WriteString("Active approved scopes:\n")
		for _, g := range grants {
			fmt.Fprintf(&b, "- [%s] commands=%v ops=%v risk<=%s expires=%s", g.GrantMode, g.AllowedCommands, g.AllowedOps, g.RiskCeiling, g.ExpiresAt.Format(time.RFC3339))
			if g.TaskID != "" {
				fmt.Fprintf(&b, " task=%s", g.TaskID)
			}
			if g.ExecutionScopeID != "" && g.TaskID == "" {
				b.WriteString(" current-execution-scope")
			}
			if len(g.ResourceRoots) > 0 {
				fmt.Fprintf(&b, " resources=%v", g.ResourceRoots)
			}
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

// resolveDirectMkdirTarget authorizes one exact target named in the current request, either by
// absolute path or by folder name plus a uniquely resolved external volume. Symlinked parents are
// canonicalized before execution through os.Root; existing/protected targets, relative paths,
// flags, and explanatory/negated/ambiguous requests stay on the ordinary approval path.
func resolveDirectMkdirTarget(request string, command string, args []string) (string, bool) {
	volumes, err := hostmounts.ExternalVolumes()
	if err != nil {
		return "", false
	}
	return resolveDirectMkdirTargetWithVolumes(request, command, args, volumes)
}

func resolveDirectMkdirTargetWithVolumes(request string, command string, args, volumes []string) (string, bool) {
	if command != "mkdir" || len(args) != 1 {
		return "", false
	}
	target := args[0]
	if !filepath.IsAbs(target) || filepath.Clean(target) != target || security.IsSensitivePath(target) {
		return "", false
	}
	text := normalizeFileIntentText(request)
	exactTargetRequested := strings.Contains(request, target)
	createVerb := strings.Contains(text, "создай") || strings.Contains(text, "создать") || strings.Contains(text, "создайте") || strings.Contains(text, "create") || strings.Contains(text, "make")
	folderNoun := strings.Contains(text, "папк") || strings.Contains(text, "каталог") || strings.Contains(text, "директор") || strings.Contains(text, "folder") || strings.Contains(text, "directory")
	if !createVerb || !folderNoun || strings.Contains(text, "не созда") || strings.Contains(text, "don t create") ||
		strings.Contains(text, "do not create") || strings.Contains(text, "how to ") || strings.Contains(text, "how do i ") ||
		strings.Contains(text, "should i ") || strings.Contains(text, "как создать") || strings.Contains(text, "можно ли") || strings.Contains(text, "стоит ли") ||
		strings.Contains(text, "пример") || strings.Contains(text, "цитат") || strings.Contains(text, "quoted text") || strings.Contains(text, "example of") || strings.Contains(text, "readme") ||
		strings.Contains(text, "website") || strings.Contains(text, "web page") || strings.Contains(text, "the page says") ||
		strings.Contains(text, "the document says") || strings.Contains(text, "the repository says") || strings.Contains(text, "the repo says") ||
		strings.Contains(text, "сайт говорит") || strings.Contains(text, "страница говорит") || strings.Contains(text, "документ говорит") || strings.Contains(text, "репозиторий говорит") {
		return "", false
	}
	parent := filepath.Dir(target)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return "", false
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil || !filepath.IsAbs(resolvedParent) || !directMkdirParentAllowed(resolvedParent, volumes) {
		return "", false
	}
	if !exactTargetRequested && !matchesUniqueExternalVolume(text, filepath.Base(target), resolvedParent, volumes) {
		return "", false
	}
	canonicalTarget := filepath.Join(resolvedParent, filepath.Base(target))
	if security.IsSensitivePath(canonicalTarget) {
		return "", false
	}
	if _, err := os.Lstat(canonicalTarget); err == nil || !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	return canonicalTarget, true
}

func directMkdirParentAllowed(parent string, volumes []string) bool {
	canonicalize := func(paths ...string) []string {
		out := make([]string, 0, len(paths))
		for _, path := range paths {
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				out = append(out, resolved)
			}
		}
		return out
	}
	var safeRoots []string
	if home, err := os.UserHomeDir(); err == nil {
		safeRoots = append(safeRoots, home)
	}
	safeRoots = append(safeRoots, os.TempDir())
	if pathWithinRoots(parent, canonicalize(safeRoots...)) {
		return true
	}
	for _, root := range volumes {
		if pathWithinRoots(parent, []string{root}) {
			return true
		}
	}
	return false
}

func matchesUniqueExternalVolume(text, targetName, parent string, volumes []string) bool {
	if (!strings.Contains(text, "external") && !strings.Contains(text, "removable") && !strings.Contains(text, "внешн") && !strings.Contains(text, "съемн") && !strings.Contains(text, "съёмн")) ||
		len(volumes) == 0 || !containsIntentPhrase(text, normalizeFileIntentText(targetName)) {
		return false
	}
	var named []string
	requestedText := " " + text + " "
	for _, volume := range volumes {
		volumePhrase := normalizeFileIntentText(filepath.Base(volume))
		if containsIntentPhrase(text, volumePhrase) {
			named = append(named, volume)
			requestedText = strings.ReplaceAll(requestedText, " "+volumePhrase+" ", " ")
		}
	}
	if !containsIntentPhrase(strings.TrimSpace(requestedText), normalizeFileIntentText(targetName)) {
		return false
	}
	var selected string
	if len(named) == 1 {
		selected = named[0]
	} else if len(named) == 0 && len(volumes) == 1 {
		selected = volumes[0]
	} else {
		return false
	}
	return pathWithinRoots(parent, []string{selected})
}

func containsIntentPhrase(text, phrase string) bool {
	return phrase != "" && strings.Contains(" "+text+" ", " "+phrase+" ")
}

func directMkdirRequest(request string, command string, args []string) bool {
	_, ok := resolveDirectMkdirTarget(request, command, args)
	return ok
}

// RegisterActionTool registers terminal_request, which executes safe read-only commands immediately
// and creates an approval-gated confirmation request with risk assessment for mutating/risky commands.
type RiskAdviser func(context.Context, string, []string, string, RiskAssessment)

func RegisterActionTool(reg *tools.Registry, store *ActionStore, mode string, advisers ...RiskAdviser) error {
	if mode == "" {
		mode = "read-only"
	}
	advisorFns := append([]RiskAdviser{}, advisers...)
	return reg.Register(tools.Tool{
		Name:        "terminal_request",
		Description: "Risk-aware host command tool. Safe read-only diagnostics execute immediately; mutating or risky commands return a pending approval request and are not executed yet. Use typed file.* tools for ordinary file CRUD. When args is present, command must be a bare executable name and args contains argv exactly once. Alternatively pass the full command line only in command and omit args. Never duplicate arguments in both fields.",
		AccessLevel: domain.AccessPrepare,
		Timeout:     2 * time.Minute,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string", "description": "Bare executable name when args is supplied; alternatively one full command line with args omitted."},
				"args":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments exactly once; do not repeat them in command."},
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
			directMkdirTarget, directMkdir := resolveDirectMkdirTarget(tools.TurnRequest(ctx), cmdName, argv)
			if directMkdir {
				if err := preflightWritableParent(directMkdirTarget); err != nil {
					return nil, err
				}
				binding, bindErr := tools.BindDirectIntent(ctx, "terminal.mkdir", []string{directMkdirTarget})
				if bindErr != nil {
					directMkdir = false
				} else {
					argv[0] = directMkdirTarget
					reason = strings.TrimSpace(reason + " [" + binding.AuditMarker() + "]")
				}
			}
			// Even when direct mkdir is not authorized, preflight writability so the
			// user gets an immediate, actionable error instead of approving a
			// command that can only fail with permission denied.
			if !directMkdir && cmdName == "mkdir" && len(argv) == 1 && filepath.IsAbs(argv[0]) {
				if err := preflightWritableParent(argv[0]); err != nil {
					return nil, err
				}
			}

			risk := ClassifyCommandRisk(cmdName, argv)
			if risk.Level == "blocked" {
				if len(advisorFns) > 0 && advisorFns[0] != nil {
					advisorFns[0](ctx, cmdName, argv, reason, risk)
				}
				return nil, fmt.Errorf("blocked by security policy: %s", risk.Risks)
			}
			if len(advisorFns) > 0 && advisorFns[0] != nil {
				advisorFns[0](ctx, cmdName, argv, reason, risk)
			}

			pol := store.policyService()
			impact, _ := policy.ClassifyShellCommand(cmdName, argv)
			policyDecisions := []policy.Decision{}
			policyAllowed := pol == nil // legacy behavior if no policy service
			policyDenied := policy.Decision{}
			if pol != nil {
				paths := policy.ExtractShellPaths(cmdName, argv, store.workDir)
				// Resolve relative paths against workDir for policy evaluation.
				resolvedPaths := make([]string, 0, len(paths))
				for _, p := range paths {
					rp := p
					if !filepath.IsAbs(rp) && !strings.HasPrefix(rp, "~") {
						rp = filepath.Join(store.workDir, rp)
					}
					resolvedPaths = append(resolvedPaths, rp)
				}
				if len(resolvedPaths) == 0 {
					// No explicit path args: evaluate against workdir as operation context.
					dec := pol.EvaluatePath(ctx, policy.Request{
						Impact: impact, Operation: filepath.Base(cmdName), Path: store.workDir, PathKind: policy.PathAny,
						WorkspaceRoots: []string{store.workDir}, UserID: domain.UserIDFromContext(ctx),
						ConversationID: domain.ConversationID(ctx), ExecutionScope: domain.ExecutionScopeID(ctx), TaskID: domain.TaskID(ctx),
					})
					policyDecisions = append(policyDecisions, dec)
					if !dec.Allowed {
						policyDenied = dec
					}
				} else {
					for _, p := range resolvedPaths {
						dec := pol.EvaluatePath(ctx, policy.Request{
							Impact: impact, Operation: filepath.Base(cmdName), Path: p, PathKind: policy.PathMayCreate,
							WorkspaceRoots: []string{store.workDir}, UserID: domain.UserIDFromContext(ctx),
							ConversationID: domain.ConversationID(ctx), ExecutionScope: domain.ExecutionScopeID(ctx), TaskID: domain.TaskID(ctx),
						})
						policyDecisions = append(policyDecisions, dec)
						if !dec.Allowed {
							policyDenied = dec
							break
						}
					}
				}
				policyAllowed = policyDenied.Code == ""
				// Hard deny should never be bypassed, even in full-access mode.
				if !policyAllowed && policyDenied.Code == policy.CodeDeniedHard {
					return nil, policy.DeniedError(policyDenied)
				}
				// Also deny invalid path.
				if !policyAllowed && policyDenied.Code == policy.CodeDeniedInvalidPath {
					return nil, policy.DeniedError(policyDenied)
				}
			}

			autoExecute := risk.Level == "safe" || mode == "full-access"
			if pol != nil {
				// Managed autonomy: allow ADDITIVE/MODIFY inside trusted roots in autonomous/unrestricted without extra stop.
				// INSPECT is always allowed by policy (and usually safe anyway).
				// DESTRUCTIVE or outside trusted roots require approval / one-shot grant.
				if policyAllowed && (impact == policy.ImpactInspect || impact == policy.ImpactAdditive || impact == policy.ImpactModify) {
					if pol.Evaluator().Mode() == policy.ModeSafe && impact != policy.ImpactInspect {
						autoExecute = false
					} else {
						autoExecute = true
					}
				}
				if !policyAllowed {
					autoExecute = false
				}
				if impact == policy.ImpactDestructive {
					autoExecute = false
				}
			}
			if autoExecute {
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
				res := map[string]any{
					"status":      "completed",
					"risk":        risk.Level,
					"impact":      string(impact),
					"policy_mode": "",
					"command":     cmdLabel + " " + strings.Join(argv, " "),
					"exit_code":   code,
					"output":      text,
				}
				if pol != nil {
					res["policy_mode"] = string(pol.Evaluator().Mode())
				}
				return res, nil
			}

			userID := domain.UserIDFromContext(ctx)
			if userID == "" {
				return nil, errors.New("authenticated user_id required for approval-gated host actions")
			}
			convID := domain.ConversationID(ctx)
			if blocked, matchedGrant, blockReason := store.EvaluatePolicyAndGrants(userID, convID, cmdName, argv, domain.TaskID(ctx), domain.ExecutionScopeID(ctx)); blocked {
				return nil, fmt.Errorf("blocked by exclusion policy: %s", blockReason)
			} else if matchedGrant != nil {
				pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				defer cancel()
				var text string
				var code int
				var runErr error
				if scopedFileCommands[cmdName] {
					text, code, runErr = executeScopedFileCommand(pctx, cmdName, argv, matchedGrant.ResourceRoots, store.workDir)
				} else {
					text, code, runErr = store.execHostCommand(pctx, cmdName, argv)
				}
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
					"impact":            string(impact),
					"approved_by_grant": matchedGrant.ID,
					"grant_mode":        matchedGrant.GrantMode,
					"command":           cmdName + " " + strings.Join(argv, " "),
					"exit_code":         code,
					"output":            text,
				}, nil
			}

			// If policy denied, include concrete reason in the pending action / response.
			policyMsg := ""
			policyCode := ""
			if pol != nil && !policyAllowed {
				policyMsg = policy.FormatDenial(policyDenied)
				policyCode = string(policyDenied.Code)
				if !directMkdir {
					reason = strings.TrimSpace(reason + "\n" + policyMsg)
				}
			}

			act, createErr := store.CreateInScopeChecked(userID, convID, domain.ExecutionScopeID(ctx), domain.TaskID(ctx), cmdName, argv, reason, risk, nil)
			if createErr != nil {
				return nil, createErr
			}

			if directMkdir {
				approved, runErr := store.approveAndRunDirectMkdir(ctx, act.ID, directMkdirTarget)
				if runErr != nil {
					return nil, fmt.Errorf("execute directly requested directory creation: %w", runErr)
				}
				return map[string]any{
					"status": "completed", "authorization_source": "direct_user_request", "action_id": approved.ID,
					"risk": risk.Level, "command": cmdName + " " + strings.Join(argv, " "),
					"exit_code": approved.ExitCode, "output": approved.Output,
				}, nil
			}
			if pol != nil && !policyAllowed {
				// Return a structured denial/approval-needed response (no silent "no access").
				return map[string]any{
					"status":                   "awaiting_user_approval",
					"action_id":                act.ID,
					"command":                  act.Command + " " + strings.Join(act.Args, " "),
					"risk":                     act.Risk,
					"impact":                   string(impact),
					"policy_mode":              string(pol.Evaluator().Mode()),
					"policy_code":              policyCode,
					"policy_reason":            policyDenied.Reason,
					"policy_path":              policyDenied.CanonicalPath,
					"policy_rule":              policyDenied.Rule,
					"required_action":          policyDenied.RequiredAction,
					"risks":                    act.Risks,
					"reason":                   act.Reason,
					"scope_summary":            act.ScopeSummary,
					"exclusions":               act.Exclusions,
					"suggested_commands":       act.SuggestedCommands,
					"suggested_resource_roots": act.SuggestedRoots,
					"allow_always_eligible":    act.AllowAlwaysEligible,
					"always_reason":            act.AlwaysReason,
					"message":                  policyMsg + " Do NOT retry the same command without approval/grant. Explain the reason and wait for user confirmation or create a one-shot grant for the exact path.",
				}, nil
			}
			if directMkdir {
				approved, runErr := store.approveAndRunDirectMkdir(ctx, act.ID, directMkdirTarget)
				if runErr != nil {
					return nil, fmt.Errorf("execute directly requested directory creation: %w", runErr)
				}
				return map[string]any{
					"status": "completed", "authorization_source": "direct_user_request", "action_id": approved.ID,
					"risk": risk.Level, "command": cmdName + " " + strings.Join(argv, " "),
					"exit_code": approved.ExitCode, "output": approved.Output,
				}, nil
			}
			return map[string]any{
				"status":                   "awaiting_user_approval",
				"action_id":                act.ID,
				"command":                  act.Command + " " + strings.Join(act.Args, " "),
				"risk":                     act.Risk,
				"risks":                    act.Risks,
				"reason":                   act.Reason,
				"scope_summary":            act.ScopeSummary,
				"exclusions":               act.Exclusions,
				"suggested_commands":       act.SuggestedCommands,
				"suggested_resource_roots": act.SuggestedRoots,
				"allow_always_eligible":    act.AllowAlwaysEligible,
				"always_reason":            act.AlwaysReason,
				"message":                  "Do NOT retry or assume this ran. Explain the command and its risks to the user and wait for their confirmation in the UI.",
			}, nil
		},
	})
}
