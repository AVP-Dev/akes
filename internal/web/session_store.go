package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
)

const sessionCookieName = "akes_session"

// Session represents an authenticated user session.
type Session struct {
	ID        string
	UserID    string
	Token     string
	CSRFToken string
	ExpiresAt time.Time
}

// SessionStore persists hashed session tokens in SQLite.
type SessionStore struct {
	db            *sql.DB
	sessionSecret string
	ttl           time.Duration
}

// NewSessionStore constructs a SQLite-backed session store.
// When sessionSecret is empty, it persists an auto-generated secret in SQLite settings so restarts keep CSRF consistent.
func NewSessionStore(db *sql.DB, sessionSecret string, ttlHours int) (*SessionStore, error) {
	if sessionSecret == "" && db != nil {
		var rawJSON string
		if err := db.QueryRow(`SELECT value_json FROM settings WHERE key = 'auth.session_secret'`).Scan(&rawJSON); err == nil {
			var decoded string
			if json.Unmarshal([]byte(rawJSON), &decoded) == nil && decoded != "" {
				sessionSecret = decoded
			}
		}
	}
	if sessionSecret == "" {
		var err error
		sessionSecret, err = security.GenerateRandomToken(32)
		if err != nil {
			return nil, err
		}
		if db != nil {
			if b, mErr := json.Marshal(sessionSecret); mErr == nil {
				_, _ = db.Exec(
					`INSERT INTO settings(key, value_json, updated_at) VALUES ('auth.session_secret', ?, ?)
					 ON CONFLICT(key) DO NOTHING`,
					string(b), time.Now().UTC().Format(time.RFC3339Nano),
				)
				var rawJSON string
				if err := db.QueryRow(`SELECT value_json FROM settings WHERE key = 'auth.session_secret'`).Scan(&rawJSON); err == nil {
					var decoded string
					if json.Unmarshal([]byte(rawJSON), &decoded) == nil && decoded != "" {
						sessionSecret = decoded
					}
				}
			}
		}
	}
	if ttlHours <= 0 {
		ttlHours = 24
	}
	return &SessionStore{
		db:            db,
		sessionSecret: sessionSecret,
		ttl:           time.Duration(ttlHours) * time.Hour,
	}, nil
}

// Create creates and persists a new session for userID, returning the raw cookie token and CSRF token.
func (s *SessionStore) Create(ctx context.Context, userID, userAgent, ipAddr string) (*Session, error) {
	rawToken, err := security.GenerateRandomToken(32)
	if err != nil {
		return nil, err
	}
	id := domain.NewID("ses")
	now := time.Now().UTC()
	exp := now.Add(s.ttl)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO auth_sessions(id, user_id, token_hash, user_agent, ip_addr, expires_at, last_seen_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id,
		userID,
		security.HashToken(rawToken),
		truncateStr(userAgent, 200),
		truncateStr(ipAddr, 64),
		exp.Format(time.RFC3339Nano),
		now.Format(time.RFC3339Nano),
		now.Format(time.RFC3339Nano),
	)
	if err != nil {
		return nil, err
	}
	return &Session{
		ID:        id,
		UserID:    userID,
		Token:     rawToken,
		CSRFToken: security.ComputeCSRFToken(rawToken, s.sessionSecret),
		ExpiresAt: exp,
	}, nil
}

// Lookup validates a raw session token from cookie and refreshes last_seen_at.
func (s *SessionStore) Lookup(ctx context.Context, rawToken string) (*Session, bool) {
	sess, _, ok := s.LookupWithUser(ctx, rawToken)
	return sess, ok
}

// LookupWithUser validates a raw session token and loads the active user owning it.
func (s *SessionStore) LookupWithUser(ctx context.Context, rawToken string) (*Session, *domain.User, bool) {
	if rawToken == "" {
		return nil, nil, false
	}
	hash := security.HashToken(rawToken)
	var id, userID, expStr string
	var u domain.User
	var roleStr, statusStr string
	var mustChange int
	err := s.db.QueryRowContext(ctx,
		`SELECT s.id, s.user_id, s.expires_at,
		        u.id, u.username, u.role, u.status, u.must_change_password, u.language, u.theme, u.max_concurrent_tasks, u.max_storage_bytes, u.last_login_at, u.created_at, u.updated_at
		 FROM auth_sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ?`,
		hash,
	).Scan(
		&id, &userID, &expStr,
		&u.ID, &u.Username, &roleStr, &statusStr, &mustChange, &u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, nil, false
	}
	u.Role = domain.UserRole(roleStr)
	u.Status = domain.UserStatus(statusStr)
	u.MustChangePassword = mustChange != 0
	exp, err := time.Parse(time.RFC3339Nano, expStr)
	if err != nil || time.Now().UTC().After(exp) || u.Status != domain.UserStatusActive {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id = ?`, id)
		return nil, nil, false
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), id)
	return &Session{
		ID:        id,
		UserID:    userID,
		Token:     rawToken,
		CSRFToken: security.ComputeCSRFToken(rawToken, s.sessionSecret),
		ExpiresAt: exp,
	}, &u, true
}

// RevokeByUser deletes all active sessions belonging to userID.
func (s *SessionStore) RevokeByUser(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ?`, userID)
	return err
}

// RevokeAllExcept deletes all sessions for userID except keepSessionID.
func (s *SessionStore) RevokeAllExcept(ctx context.Context, userID, keepSessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ? AND id != ?`, userID, keepSessionID)
	return err
}

// Delete removes a session by raw token.
func (s *SessionStore) Delete(ctx context.Context, rawToken string) {
	if rawToken == "" {
		return
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, security.HashToken(rawToken))
}

// VerifyCSRF checks header X-CSRF-Token or form field csrf_token against the active session.
func (s *SessionStore) VerifyCSRF(r *http.Request, sess *Session) bool {
	if sess == nil {
		return false
	}
	candidate := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if candidate == "" {
		candidate = strings.TrimSpace(r.FormValue("csrf_token"))
	}
	return security.VerifyCSRFToken(candidate, sess.Token, s.sessionSecret)
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
