package approvals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrApprovalRequired    = errors.New("explicit user approval is required")
	ErrApprovalSpecChanged = errors.New("task specification changed since approval; re-approval required")
)

// Approval binds a human authorization decision to an exact task version and action type.
type Approval struct {
	ID           string             `json:"id"`
	TaskID       string             `json:"task_id"`
	SpecHash     string             `json:"spec_hash"`
	ProjectID    string             `json:"project_id,omitempty"`
	ActionType   domain.AccessLevel `json:"action_type"`
	AllowedScope []string           `json:"allowed_scope,omitempty"`
	GrantedBy    string             `json:"granted_by"`
	Note         string             `json:"note,omitempty"`
	CreatedAt    string             `json:"created_at"`
	RevokedAt    string             `json:"revoked_at,omitempty"`
}

// Service manages approval grants, verification, and revocation.
type Service struct {
	store *storage.Store
}

func NewService(store *storage.Store) *Service {
	return &Service{store: store}
}

// Grant persists a new approval record bound to taskID + specHash + actionType.
func (s *Service) Grant(ctx context.Context, taskID, specHash, projectID string, actionType domain.AccessLevel, allowedScope []string, grantedBy, note string) (Approval, error) {
	if taskID == "" || specHash == "" || grantedBy == "" {
		return Approval{}, errors.New("task_id, spec_hash, and granted_by are required")
	}
	scopeJSON := "[]"
	if len(allowedScope) > 0 {
		if b, err := json.Marshal(allowedScope); err == nil {
			scopeJSON = string(b)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	a := Approval{
		ID:           domain.NewID("apr"),
		TaskID:       taskID,
		SpecHash:     specHash,
		ProjectID:    projectID,
		ActionType:   actionType,
		AllowedScope: allowedScope,
		GrantedBy:    grantedBy,
		Note:         note,
		CreatedAt:    now,
	}
	userID := domain.UserIDFromContext(ctx)
	_, err := s.store.DB().ExecContext(ctx, `
		INSERT INTO approvals(id, user_id, task_id, spec_hash, project_id, action_type, allowed_scope_json, granted_by, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, userID, a.TaskID, a.SpecHash, a.ProjectID, string(a.ActionType), scopeJSON, a.GrantedBy, a.Note, a.CreatedAt,
	)
	if err != nil {
		return Approval{}, err
	}
	s.store.RecordAudit(ctx, "approval", "grant", grantedBy, "task", taskID, "ok", map[string]any{
		"approval_id": a.ID,
		"action_type": actionType,
		"spec_hash":   specHash,
	})
	return a, nil
}

// Verify checks that an active, unrevoked approval exists for taskID, actionType, and currentSpecHash.
func (s *Service) Verify(ctx context.Context, taskID, currentSpecHash string, actionType domain.AccessLevel) (Approval, error) {
	userID := domain.UserIDFromContext(ctx)
	var a Approval
	var scopeJSON string
	err := s.store.DB().QueryRowContext(ctx, `
		SELECT id, task_id, spec_hash, project_id, action_type, allowed_scope_json, granted_by, note, created_at
		FROM approvals
		WHERE task_id = ? AND user_id = ? AND action_type = ? AND revoked_at IS NULL
		ORDER BY created_at DESC LIMIT 1`,
		taskID, userID, string(actionType),
	).Scan(&a.ID, &a.TaskID, &a.SpecHash, &a.ProjectID, &a.ActionType, &scopeJSON, &a.GrantedBy, &a.Note, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalRequired
	}
	if err != nil {
		return Approval{}, err
	}
	_ = json.Unmarshal([]byte(scopeJSON), &a.AllowedScope)
	if a.SpecHash != currentSpecHash {
		return Approval{}, ErrApprovalSpecChanged
	}
	return a, nil
}

// RevokeAllForTask revokes existing approvals when a task specification changes.
func (s *Service) RevokeAllForTask(ctx context.Context, taskID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.store.DB().ExecContext(ctx, `UPDATE approvals SET revoked_at = ? WHERE task_id = ? AND revoked_at IS NULL`, now, taskID)
	return err
}

// ListForTask returns all approval records for a task.
func (s *Service) ListForTask(ctx context.Context, taskID string) ([]Approval, error) {
	rows, err := s.store.DB().QueryContext(ctx, `
		SELECT id, task_id, spec_hash, project_id, action_type, allowed_scope_json, granted_by, note, created_at, COALESCE(revoked_at, '')
		FROM approvals WHERE task_id = ? ORDER BY created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		var a Approval
		var scopeJSON string
		if err := rows.Scan(&a.ID, &a.TaskID, &a.SpecHash, &a.ProjectID, &a.ActionType, &scopeJSON, &a.GrantedBy, &a.Note, &a.CreatedAt, &a.RevokedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(scopeJSON), &a.AllowedScope)
		out = append(out, a)
	}
	return out, rows.Err()
}
