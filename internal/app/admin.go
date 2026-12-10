package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execution"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/scheduler"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
)

type adminPageData struct {
	Version               string
	Uptime                string
	MemAllocMB            string
	Goroutines            int
	NumCPU                int
	StorageMB             string
	SQLiteStatus          string
	TotalUsers            int
	ActiveTasks           int
	QueuedTasks           int
	AutomationQueue       *scheduler.QueueStatus
	TotalExecutions       int
	TotalAuditEvents      int
	MaxConcurrentTasks    int
	AllowedLocalEndpoints string
	AllowedProjectRoots   string
	SandboxDetected       string
	HasLLMKey             bool
	HasGitHubToken        bool
	HasASRKey             bool
	Config                *config.Config
	Connections           []providers.Connection
	Users                 []domain.User
}

func (a *Application) loadAdminPageData(ctx context.Context) adminPageData {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	// Keep the admin page request bounded: full SQLite integrity checks are explicit
	// maintenance work and run only when the administrator presses the check button.
	sqliteStatus := "not_checked"

	userList, _ := a.Users.List(ctx)
	var activeTasks, queuedTasks, totalExecs, totalAudits int
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status IN ('running', 'verifying')`).Scan(&activeTasks)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status = 'queued'`).Scan(&queuedTasks)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM task_executions`).Scan(&totalExecs)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&totalAudits)
	var automationQueue *scheduler.QueueStatus
	if a.Scheduler != nil {
		if status, err := a.Scheduler.QueueStatus(ctx); err == nil {
			automationQueue = &status
		}
	}

	cfgSnap := a.currentConfig()
	// Show effective task-budget defaults in the form when runtime config leaves them unset.
	if cfgSnap.Execution.MaxLLMCallsPerTask <= 0 {
		cfgSnap.Execution.MaxLLMCallsPerTask = execution.DefaultMaxLLMCallsPerTask
	}
	if cfgSnap.Execution.MaxTokensPerTask <= 0 {
		cfgSnap.Execution.MaxTokensPerTask = execution.DefaultMaxTokensPerTask
	}
	// Stat the database and WAL instead of recursively walking the entire data directory.
	// DirSize can block page rendering when users/models/attachments have accumulated.
	var storageBytes int64
	for _, path := range []string{cfgSnap.Storage.DBPath, cfgSnap.Storage.DBPath + "-wal"} {
		if info, err := os.Stat(path); err == nil {
			storageBytes += info.Size()
		}
	}
	conns, _ := a.Providers.ListConnections(ctx)
	return adminPageData{
		Version:               web.Version,
		Uptime:                time.Since(a.StartedAt).Round(time.Second).String(),
		MemAllocMB:            fmt.Sprintf("%.1f", float64(ms.Alloc)/(1024*1024)),
		Goroutines:            runtime.NumGoroutine(),
		NumCPU:                runtime.NumCPU(),
		StorageMB:             fmt.Sprintf("%.2f", float64(storageBytes)/(1024*1024)),
		SQLiteStatus:          sqliteStatus,
		TotalUsers:            len(userList),
		ActiveTasks:           activeTasks,
		QueuedTasks:           queuedTasks,
		AutomationQueue:       automationQueue,
		TotalExecutions:       totalExecs,
		TotalAuditEvents:      totalAudits,
		MaxConcurrentTasks:    cfgSnap.Execution.MaxConcurrentTasks,
		AllowedLocalEndpoints: strings.Join(cfgSnap.Execution.AllowedLocalEndpoints, ", "),
		AllowedProjectRoots:   strings.Join(cfgSnap.Execution.AllowedProjectRoots, ", "),
		SandboxDetected:       string(security.DetectSandbox(cfgSnap.Execution.SandboxMode)),
		HasLLMKey:             cfgSnap.LLM.Chat.APIKey != "" || os.Getenv(cfgSnap.LLM.Chat.APIKeyEnv) != "",
		HasGitHubToken:        cfgSnap.GitHub.Token != "" || os.Getenv(cfgSnap.GitHub.TokenEnv) != "",
		HasASRKey:             cfgSnap.ASR.APIKey != "" || os.Getenv(cfgSnap.ASR.APIKeyEnv) != "",
		Config:                &cfgSnap,
		Connections:           conns,
		Users:                 userList,
	}
}

func (a *Application) verifyAdminReauth(r *http.Request) (*domain.User, bool) {
	actor := domain.UserFromContext(r.Context())
	if actor == nil || actor.Role != domain.RoleAdmin {
		return nil, false
	}
	adminPass := r.FormValue("admin_password")
	_, hash, err := a.Users.GetAuthByID(r.Context(), actor.ID)
	if err != nil || !security.VerifyPassword(adminPass, hash) {
		return actor, false
	}
	return actor, true
}

func (a *Application) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		if actor != nil {
			a.Store.RecordAudit(r.Context(), "admin", "create_user_reauth_failed", actor.Username, "user", "", "denied", nil)
		}
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	role := domain.UserRole(strings.TrimSpace(r.FormValue("role")))
	if role == "" {
		role = domain.RoleUser
	}
	tempPass := r.FormValue("temp_password")
	hash, err := security.HashPassword(tempPass)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfgSnap := a.currentConfig()
	created, err := a.Users.CreateUser(r.Context(), username, role, hash, true, cfgSnap.UI.DefaultLanguage, cfgSnap.UI.DefaultTheme)
	if errors.Is(err, users.ErrInvalidUsername) || errors.Is(err, users.ErrUserExists) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "failed to create user", http.StatusInternalServerError)
		return
	}
	a.Store.RecordAudit(r.Context(), "admin", "create_user", actor.Username, "user", created.ID, "ok", map[string]any{"role": created.Role})
	http.Redirect(w, r, "/admin?notice=user_created", http.StatusSeeOther)
}

func (a *Application) handleAdminBlockUser(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	targetID := r.PathValue("id")
	if err := a.Users.SetStatus(r.Context(), targetID, domain.UserStatusBlocked); err != nil {
		if errors.Is(err, users.ErrLastAdmin) || errors.Is(err, users.ErrUserNotFound) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "failed to block user", http.StatusInternalServerError)
		return
	}
	// Stop active LLM loops and SSE streams immediately for the blocked user.
	a.Conversation.StopByUser(targetID)
	a.Web.CloseUserStreams(targetID)
	// Cancel any active/queued/approved tasks belonging to the blocked user.
	userCtx := domain.WithUser(r.Context(), &domain.User{ID: targetID})
	if list, err := a.Tasks.List(userCtx, "", "", 200); err == nil {
		for _, t := range list {
			switch t.Status {
			case domain.TaskApproved, domain.TaskQueued, domain.TaskRunning, domain.TaskVerifying:
				_ = a.Runner.CancelTask(userCtx, t.ID)
			}
		}
	}
	a.Store.RecordAudit(r.Context(), "admin", "block_user", actor.Username, "user", targetID, "ok", nil)
	http.Redirect(w, r, "/admin?notice=user_blocked", http.StatusSeeOther)
}

func (a *Application) handleAdminUnblockUser(w http.ResponseWriter, r *http.Request) {
	actor := domain.UserFromContext(r.Context())
	targetID := r.PathValue("id")
	if err := a.Users.SetStatus(r.Context(), targetID, domain.UserStatusActive); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.Store.RecordAudit(r.Context(), "admin", "unblock_user", actor.Username, "user", targetID, "ok", nil)
	http.Redirect(w, r, "/admin?notice=user_unblocked", http.StatusSeeOther)
}

func (a *Application) handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	targetID := r.PathValue("id")
	tempPass := r.FormValue("temp_password")
	hash, err := security.HashPassword(tempPass)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := a.Users.UpdatePassword(r.Context(), targetID, hash, true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.Conversation.StopByUser(targetID)
	a.Web.CloseUserStreams(targetID)
	a.Store.RecordAudit(r.Context(), "admin", "reset_password", actor.Username, "user", targetID, "ok", nil)
	http.Redirect(w, r, "/admin?notice=password_reset", http.StatusSeeOther)
}

func (a *Application) handleAdminRevokeSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	targetID := r.PathValue("id")
	if err := a.Web.Sessions().RevokeByUser(r.Context(), targetID); err != nil {
		http.Error(w, "failed to revoke sessions", http.StatusInternalServerError)
		return
	}
	a.Conversation.StopByUser(targetID)
	a.Web.CloseUserStreams(targetID)
	a.Store.RecordAudit(r.Context(), "admin", "revoke_sessions", actor.Username, "user", targetID, "ok", nil)
	http.Redirect(w, r, "/admin?notice=sessions_revoked", http.StatusSeeOther)
}

func (a *Application) handleAdminIntegrityCheck(w http.ResponseWriter, r *http.Request) {
	actor := domain.UserFromContext(r.Context())
	if err := a.Store.IntegrityCheck(r.Context()); err != nil {
		a.Store.RecordAudit(r.Context(), "admin", "integrity_check", actor.Username, "sqlite", "akes.db", "failed", map[string]any{"err": err.Error()})
		http.Error(w, "integrity check failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	a.Store.RecordAudit(r.Context(), "admin", "integrity_check", actor.Username, "sqlite", "akes.db", "ok", nil)
	http.Redirect(w, r, "/admin?notice=integrity_ok", http.StatusSeeOther)
}

func (a *Application) handleAdminUpdateUserLimits(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	targetID := r.PathValue("id")
	maxTasks, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_concurrent_tasks")))
	maxStorageMB, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("max_storage_mb")), 10, 64)
	if err := a.Users.SetLimits(r.Context(), targetID, maxTasks, maxStorageMB*1024*1024); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.Store.RecordAudit(r.Context(), "admin", "update_user_limits", actor.Username, "user", targetID, "ok", map[string]any{"max_concurrent_tasks": maxTasks})
	http.Redirect(w, r, "/admin?notice=limits_updated", http.StatusSeeOther)
}

func (a *Application) handleAdminUpdateSystemLimits(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.verifyAdminReauth(r)
	if !ok {
		http.Error(w, "admin re-authentication failed", http.StatusUnauthorized)
		return
	}
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	candidate := *a.Config
	oldMaxTasks := a.Config.Execution.MaxConcurrentTasks
	if raw := strings.TrimSpace(r.FormValue("max_concurrent_tasks")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			http.Error(w, "max_concurrent_tasks must be > 0", http.StatusBadRequest)
			return
		}
		candidate.Execution.MaxConcurrentTasks = v
	}
	rawEndpoints := strings.TrimSpace(r.FormValue("allowed_local_endpoints"))
	var endpoints []string
	if rawEndpoints != "" {
		for _, part := range strings.Split(rawEndpoints, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				endpoints = append(endpoints, p)
			}
		}
	}
	candidate.Execution.AllowedLocalEndpoints = endpoints
	if err := candidate.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := candidate.SaveRuntimeOverrides(); err != nil {
		http.Error(w, "failed to save runtime overrides: "+err.Error(), http.StatusInternalServerError)
		return
	}
	*a.Config = candidate
	a.Store.RecordAudit(r.Context(), "admin", "update_system_limits", actor.Username, "system", "limits", "ok", map[string]any{"allowed_local_endpoints_count": len(endpoints)})
	notice := "system_limits_updated"
	if candidate.Execution.MaxConcurrentTasks != oldMaxTasks {
		notice = "system_limits_restart_required"
	}
	http.Redirect(w, r, "/admin?notice="+notice, http.StatusSeeOther)
}
