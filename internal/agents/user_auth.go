package agents

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/AVP-Dev/akes/internal/storage"
)

// UserCLIStatus describes a specific user's isolated CLI authentication state for an agent.
type UserCLIStatus struct {
	UserID      string `json:"user_id"`
	AgentName   string `json:"agent_name"`
	AuthStatus  string `json:"auth_status"` // "authenticated", "unauthenticated", "unavailable", "unknown"
	CLIHomeDir  string `json:"cli_home_dir"`
	LastChecked string `json:"last_checked_at"`
}

// CLIHomeForUser returns the isolated per-user CLI HOME directory under dataDir.
func CLIHomeForUser(dataDir, userID string) string {
	if dataDir == "" || userID == "" {
		return ""
	}
	return filepath.Join(dataDir, "cli_home", userID)
}

var adapterAuthMarkerFiles = map[string][]string{
	"codex":    {".codex/auth.json", ".config/codex/auth.json"},
	"claude":   {".claude/.credentials.json", ".claude.json"},
	"opencode": {".config/opencode/auth.json", ".local/share/opencode/auth.json"},
	"agy":      {".config/agy/auth.json", ".agy/auth.json"},
	"pi":       {".pi/auth.json", ".pi/agent/auth.json"},
	"omp":      {".omp/auth.json", ".omp/agent/auth.json"},
}

// CheckUserCLIAuth inspects the user's isolated CLI HOME for known official auth artifacts
// without ever trusting or copying the host's global $HOME credentials.
func CheckUserCLIAuth(ctx context.Context, st *storage.Store, dataDir, userID, agentName string, binaryAvailable bool) UserCLIStatus {
	cliHome := CLIHomeForUser(dataDir, userID)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	status := "unknown"
	if !binaryAvailable {
		status = "unavailable"
	} else if cliHome != "" {
		markers := adapterAuthMarkerFiles[agentName]
		if len(markers) > 0 {
			status = "unauthenticated"
			for _, rel := range markers {
				if info, err := os.Stat(filepath.Join(cliHome, rel)); err == nil && !info.IsDir() {
					status = "authenticated"
					break
				}
			}
		}
	}

	if st != nil && userID != "" {
		_, _ = st.DB().ExecContext(ctx, `
			INSERT INTO user_cli_agents(user_id, agent_name, auth_status, cli_home_dir, last_checked_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(user_id, agent_name) DO UPDATE SET
				auth_status = excluded.auth_status,
				cli_home_dir = excluded.cli_home_dir,
				last_checked_at = excluded.last_checked_at`,
			userID, agentName, status, cliHome, now,
		)
	}

	return UserCLIStatus{
		UserID:      userID,
		AgentName:   agentName,
		AuthStatus:  status,
		CLIHomeDir:  cliHome,
		LastChecked: now,
	}
}

// RevokeUserCLIAuth removes per-user CLI auth artifacts inside cli_home/<user_id> (never touching host $HOME).
func RevokeUserCLIAuth(ctx context.Context, st *storage.Store, dataDir, userID, agentName string) UserCLIStatus {
	cliHome := CLIHomeForUser(dataDir, userID)
	if cliHome != "" {
		for _, rel := range adapterAuthMarkerFiles[agentName] {
			_ = os.Remove(filepath.Join(cliHome, rel))
		}
	}
	return CheckUserCLIAuth(ctx, st, dataDir, userID, agentName, true)
}
