package web

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
)

const sessionCookieName = "akes_session"

// Session represents an authenticated single-user session.
type Session struct {
	ID        string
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
func NewSessionStore(db *sql.DB, sessionSecret string, ttlHours int) (*SessionStore, error) {
	if sessionSecret == "" {
		var err error
		sessionSecret, err = security.GenerateRandomToken(32)
		if err != nil {
			return nil, err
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

// Create creates and persists a new session, returning the raw cookie token and CSRF token.
func (s *SessionStore) Create(ctx context.Context, userAgent, ipAddr string) (*Session, error) {
	rawToken, err := security.GenerateRandomToken(32)
	if err != nil {
		return nil, err
	}
	id := domain.NewID("ses")
	now := time.Now().UTC()
	exp := now.Add(s.ttl)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO auth_sessions(id, token_hash, user_agent, ip_addr, expires_at, last_seen_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id,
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
		Token:     rawToken,
		CSRFToken: security.ComputeCSRFToken(rawToken, s.sessionSecret),
		ExpiresAt: exp,
	}, nil
}

// Lookup validates a raw session token from cookie and refreshes last_seen_at.
func (s *SessionStore) Lookup(ctx context.Context, rawToken string) (*Session, bool) {
	if rawToken == "" {
		return nil, false
	}
	hash := security.HashToken(rawToken)
	var id, expStr string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, expires_at FROM auth_sessions WHERE token_hash = ?`,
		hash,
	).Scan(&id, &expStr)
	if err != nil {
		return nil, false
	}
	exp, err := time.Parse(time.RFC3339Nano, expStr)
	if err != nil || time.Now().UTC().After(exp) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id = ?`, id)
		return nil, false
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at = ? WHERE id = ?`, time.Now().UTC().Format(time.RFC3339Nano), id)
	return &Session{
		ID:        id,
		Token:     rawToken,
		CSRFToken: security.ComputeCSRFToken(rawToken, s.sessionSecret),
		ExpiresAt: exp,
	}, true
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
