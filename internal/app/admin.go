package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
)

type adminPageData struct {
	Version          string
	Uptime           string
	MemAllocMB       string
	Goroutines       int
	NumCPU           int
	StorageMB        string
	SQLiteStatus     string
	TotalUsers       int
	ActiveTasks      int
	QueuedTasks      int
	TotalExecutions  int
	TotalAuditEvents int
	Users            []domain.User
}

func (a *Application) loadAdminPageData(ctx context.Context) adminPageData {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	sqliteStatus := "ok"
	if err := a.Store.IntegrityCheck(ctx); err != nil {
		sqliteStatus = "error"
	}

	userList, _ := a.Users.List(ctx)
	var activeTasks, queuedTasks, totalExecs, totalAudits int
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status IN ('running', 'verifying')`).Scan(&activeTasks)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE status = 'queued'`).Scan(&queuedTasks)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM task_executions`).Scan(&totalExecs)
	_ = a.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&totalAudits)

	storageBytes := storage.DirSize(a.Config.Storage.DataDir)
	return adminPageData{
		Version:          web.Version,
		Uptime:           time.Since(a.StartedAt).Round(time.Second).String(),
		MemAllocMB:       fmt.Sprintf("%.1f", float64(ms.Alloc)/(1024*1024)),
		Goroutines:       runtime.NumGoroutine(),
		NumCPU:           runtime.NumCPU(),
		StorageMB:        fmt.Sprintf("%.2f", float64(storageBytes)/(1024*1024)),
		SQLiteStatus:     sqliteStatus,
		TotalUsers:       len(userList),
		ActiveTasks:      activeTasks,
		QueuedTasks:      queuedTasks,
		TotalExecutions:  totalExecs,
		TotalAuditEvents: totalAudits,
		Users:            userList,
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
	created, err := a.Users.CreateUser(r.Context(), username, role, hash, true, a.Config.UI.DefaultLanguage, a.Config.UI.DefaultTheme)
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
	actor := domain.UserFromContext(r.Context())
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
	actor := domain.UserFromContext(r.Context())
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
