package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	Status         string    `json:"status"` // "pending", "approved", "rejected"
	Output         string    `json:"output,omitempty"`
	ExitCode       int       `json:"exit_code,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// ActionStore manages pending approval-gated host actions scoped by user_id.
type ActionStore struct {
	mu      sync.Mutex
	workDir string
	items   map[string]*PendingAction
}

// NewActionStore creates an ActionStore rooted at workDir.
func NewActionStore(workDir string) *ActionStore {
	store := &ActionStore{
		workDir: workDir,
		items:   make(map[string]*PendingAction),
	}
	store.load()
	return store
}

func (s *ActionStore) load() {
	if s.workDir == "" {
		return
	}
	fPath := filepath.Join(s.workDir, "pending_actions.json")
	data, err := os.ReadFile(fPath)
	if err != nil {
		return
	}
	var loaded map[string]*PendingAction
	if err := json.Unmarshal(data, &loaded); err == nil && loaded != nil {
		s.items = loaded
	}
}

func (s *ActionStore) saveLocked() {
	if s.workDir == "" {
		return
	}
	_ = os.MkdirAll(s.workDir, 0o700)
	fPath := filepath.Join(s.workDir, "pending_actions.json")
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return
	}
	tmp := fPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, fPath)
	}
}

// ClassifyCommandRisk classifies a host command into safe, medium, high, or blocked.
func ClassifyCommandRisk(cmd string, args []string) RiskAssessment {
	cmd = strings.TrimSpace(cmd)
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
		return RiskAssessment{Level: "high", Risks: "Modifies, creates, runs, or removes containers or images."}
	default:
		return RiskAssessment{Level: "medium", Risks: "Arbitrary host command outside the read-only diagnostics allowlist."}
	}
}

func (s *ActionStore) Create(userID, convID, cmd string, args []string, reason string, risk RiskAssessment) *PendingAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Prune stale items older than 24 hours.
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	for k, v := range s.items {
		if v.CreatedAt.Before(cutoff) {
			delete(s.items, k)
		}
	}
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
		CreatedAt:      time.Now().UTC(),
	}
	s.items[act.ID] = act
	s.saveLocked()
	return act
}

func (s *ActionStore) Get(id string) *PendingAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items[id]
}

func (s *ActionStore) GetPendingForConversation(userID, convID string) []*PendingAction {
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
	s.saveLocked()
	return act, nil
}

func (s *ActionStore) ApproveAndRun(ctx context.Context, id string) (*PendingAction, error) {
	userID := domain.UserIDFromContext(ctx)
	s.mu.Lock()
	act, ok := s.items[id]
	if !ok || act.UserID != userID {
		s.mu.Unlock()
		return nil, errors.New("pending action not found")
	}
	if act.Status != "pending" {
		s.mu.Unlock()
		return nil, fmt.Errorf("action is already %s", act.Status)
	}
	act.Status = "approved"
	s.saveLocked()
	cmdName := act.Command
	argv := append([]string(nil), act.Args...)
	s.mu.Unlock()

	if err := security.InspectExecCommand(cmdName, argv); err != nil {
		return nil, err
	}
	bin, err := exec.LookPath(cmdName)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, argv...)
	cmd.Dir = s.workDir
	cmd.Env = terminalEnv()
	outBytes, runErr := cmd.CombinedOutput()
	out := string(outBytes)
	if len(out) > maxOutput {
		out = out[:maxOutput] + "\n...[truncated]"
	}
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	s.mu.Lock()
	act.Output = out
	act.ExitCode = exitCode
	s.saveLocked()
	s.mu.Unlock()
	return act, nil
}

// RegisterActionTool registers terminal_request, which executes safe read-only commands immediately
// and creates an approval-gated confirmation request with risk assessment for mutating/risky commands.
func RegisterActionTool(reg *tools.Registry, store *ActionStore, mode string) error {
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
			cmdName = strings.TrimSpace(cmdName)
			argv := stringArgs(args["args"])
			reason, _ := args["reason"].(string)

			risk := ClassifyCommandRisk(cmdName, argv)
			if risk.Level == "blocked" {
				return nil, fmt.Errorf("blocked by security policy: %s", risk.Risks)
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
				"message":   "Explain the command and its risks to the user and wait for their confirmation in the UI.",
			}, nil
		},
	})
}
