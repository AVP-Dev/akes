package policy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

type Grant struct {
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	ConversationID string    `json:"conversation_id,omitempty"`
	TaskID         string    `json:"task_id,omitempty"`
	ExecutionScope string    `json:"execution_scope_id,omitempty"`
	Mode           Mode      `json:"mode,omitempty"`
	Impact         Impact    `json:"impact"`
	Operation      string    `json:"operation,omitempty"`
	Path           string    `json:"path"`
	CanonicalPath  string    `json:"canonical_path"`
	Reason         string    `json:"reason,omitempty"`
	Status         string    `json:"status"`
	UseCount       int       `json:"use_count"`
	MaxUses        int       `json:"max_uses"`
	CreatedAt      time.Time `json:"created_at"`
	ExpiresAt      time.Time `json:"expires_at,omitempty"`
	UsedAt         time.Time `json:"used_at,omitempty"`
	RevokedAt      time.Time `json:"revoked_at,omitempty"`
}

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func (s *Store) CreateGrant(ctx context.Context, g Grant) (Grant, error) {
	if s == nil || s.db == nil {
		return Grant{}, errors.New("policy store unavailable")
	}
	userID, err := RequireAuthenticated(ctx)
	if err != nil {
		return Grant{}, err
	}
	if strings.TrimSpace(g.CanonicalPath) == "" {
		return Grant{}, errors.New("canonical_path is required")
	}
	if g.Impact == "" {
		return Grant{}, errors.New("impact is required")
	}
	if g.MaxUses <= 0 {
		g.MaxUses = 1
	}
	now := NowUTC()
	if g.ID == "" {
		g.ID = domain.NewID("pgrant")
	}
	g.UserID = userID
	g.Status = "active"
	g.CreatedAt = now
	if g.ExpiresAt.IsZero() {
		g.ExpiresAt = now.Add(15 * time.Minute)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO policy_grants(id, user_id, conversation_id, task_id, execution_scope_id, mode, impact, operation, path, canonical_path, reason, status, use_count, max_uses, created_at, expires_at, used_at, revoked_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.UserID, g.ConversationID, g.TaskID, g.ExecutionScope, string(g.Mode), string(g.Impact), g.Operation, g.Path, g.CanonicalPath, g.Reason, g.Status, 0, g.MaxUses, g.CreatedAt.Format(time.RFC3339Nano), g.ExpiresAt.Format(time.RFC3339Nano), "", "")
	if err != nil {
		return Grant{}, fmt.Errorf("insert policy grant: %w", err)
	}
	return g, nil
}

func (s *Store) MatchAndConsume(ctx context.Context, req Request, canonical string) (*Grant, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	userID, _ := RequireAuthenticated(ctx)
	if userID == "" {
		return nil, nil
	}
	now := NowUTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRowContext(ctx, `
		SELECT id, user_id, conversation_id, task_id, execution_scope_id, mode, impact, operation, path, canonical_path, reason, status, use_count, max_uses, created_at, expires_at
		FROM policy_grants
		WHERE user_id = ? AND status = 'active' AND canonical_path = ?
		  AND (expires_at = '' OR expires_at > ?)
		  AND (conversation_id = '' OR conversation_id = ?)
		  AND (task_id = '' OR task_id = ?)
		  AND (execution_scope_id = '' OR execution_scope_id = ?)
		ORDER BY created_at DESC
		LIMIT 10
	`, userID, canonical, now, req.ConversationID, req.TaskID, req.ExecutionScope)

	// scan multiple candidates by looping; QueryRow only first - easier to use Query
	_ = row
	rows, err := tx.QueryContext(ctx, `
		SELECT id, user_id, conversation_id, task_id, execution_scope_id, mode, impact, operation, path, canonical_path, reason, status, use_count, max_uses, created_at, expires_at
		FROM policy_grants
		WHERE user_id = ? AND status = 'active' AND canonical_path = ?
		  AND (expires_at = '' OR expires_at > ?)
		  AND (conversation_id = '' OR conversation_id = ?)
		  AND (task_id = '' OR task_id = ?)
		  AND (execution_scope_id = '' OR execution_scope_id = ?)
		ORDER BY created_at DESC
		LIMIT 20
	`, userID, canonical, now, req.ConversationID, req.TaskID, req.ExecutionScope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matched *Grant
	for rows.Next() {
		var g Grant
		var mode, impact, createdAt, expiresAt string
		if err := rows.Scan(&g.ID, &g.UserID, &g.ConversationID, &g.TaskID, &g.ExecutionScope, &mode, &impact, &g.Operation, &g.Path, &g.CanonicalPath, &g.Reason, &g.Status, &g.UseCount, &g.MaxUses, &createdAt, &expiresAt); err != nil {
			return nil, err
		}
		g.Mode = Mode(mode)
		g.Impact = Impact(impact)
		g.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
		g.ExpiresAt, _ = time.Parse(time.RFC3339Nano, expiresAt)
		if g.MaxUses > 0 && g.UseCount >= g.MaxUses {
			continue
		}
		if !impactAllows(g.Impact, req.Impact) {
			continue
		}
		if g.Operation != "" && req.Operation != "" && g.Operation != req.Operation {
			continue
		}
		// scope match: grant scope empty means broader; non-empty must equal.
		if g.ConversationID != "" && g.ConversationID != req.ConversationID {
			continue
		}
		if g.TaskID != "" && g.TaskID != req.TaskID {
			continue
		}
		if g.ExecutionScope != "" && g.ExecutionScope != req.ExecutionScope {
			continue
		}
		matched = &g
		break
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if matched == nil {
		return nil, nil
	}
	usedAt := NowUTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `
		UPDATE policy_grants
		SET use_count = use_count + 1,
		    used_at = ?,
		    status = CASE WHEN use_count + 1 >= max_uses THEN 'used' ELSE status END
		WHERE id = ? AND user_id = ? AND status = 'active' AND use_count < max_uses
	`, usedAt, matched.ID, userID)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	matched.UseCount++
	matched.UsedAt, _ = time.Parse(time.RFC3339Nano, usedAt)
	if matched.UseCount >= matched.MaxUses {
		matched.Status = "used"
	}
	return matched, nil
}

func impactAllows(granted, requested Impact) bool {
	return granted.Rank() >= requested.Rank()
}

func (s *Store) Revoke(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return errors.New("policy store unavailable")
	}
	userID, err := RequireAuthenticated(ctx)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE policy_grants SET status='revoked', revoked_at=? WHERE id=? AND user_id=? AND status='active'`, NowUTC().Format(time.RFC3339Nano), id, userID)
	return err
}
