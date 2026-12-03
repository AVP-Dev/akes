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

const (
	sessionCookieName      = "akes_session"
	defaultSessionTTLHours = 720 // 30 days
	shortSessionTTL        = 24 * time.Hour
)

// Session represents an authenticated user session.
type Session struct {
	ID        string
	UserID    string
	Token     string
	CSRFToken string
	ExpiresAt time.Time
	Refreshed bool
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
		ttlHours = defaultSessionTTLHours
	}
	return &SessionStore{
		db:            db,
		sessionSecret: sessionSecret,
		ttl:           time.Duration(ttlHours) * time.Hour,
	}, nil
}

// Create creates and persists a new session for userID using the store's default TTL.
func (s *SessionStore) Create(ctx context.Context, userID, userAgent, ipAddr string) (*Session, error) {
	return s.CreateWithTTL(ctx, userID, userAgent, ipAddr, s.ttl)
}

// CreateWithTTL creates and persists a new session for userID with a specific TTL.
func (s *SessionStore) CreateWithTTL(ctx context.Context, userID, userAgent, ipAddr string, ttl time.Duration) (*Session, error) {
	if ttl <= 0 {
		ttl = s.ttl
	}
	rawToken, err := security.GenerateRandomToken(32)
	if err != nil {
		return nil, err
	}
	id := domain.NewID("ses")
	now := time.Now().UTC()
	exp := now.Add(ttl)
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
	var id, userID, expStr, createdStr, lastSeenStr string
	var u domain.User
	var roleStr, statusStr string
	var mustChange int
	err := s.db.QueryRowContext(ctx,
		`SELECT s.id, s.user_id, s.expires_at, s.created_at, s.last_seen_at,
		        u.id, u.username, u.role, u.status, u.must_change_password, u.language, u.theme, u.max_concurrent_tasks, u.max_storage_bytes, u.last_login_at, u.created_at, u.updated_at
		 FROM auth_sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ?`,
		hash,
	).Scan(
		&id, &userID, &expStr, &createdStr, &lastSeenStr,
		&u.ID, &u.Username, &roleStr, &statusStr, &mustChange, &u.Language, &u.Theme, &u.MaxConcurrentTasks, &u.MaxStorageBytes, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, nil, false
	}
	u.Role = domain.UserRole(roleStr)
	u.Status = domain.UserStatus(statusStr)
	u.MustChangePassword = mustChange != 0
	now := time.Now().UTC()
	exp, err := time.Parse(time.RFC3339Nano, expStr)
	if err != nil || now.After(exp) || u.Status != domain.UserStatusActive {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id = ?`, id)
		return nil, nil, false
	}
	// Sliding expiration: extend persistent sessions when less than 75% of TTL remains.
	refreshed := false
	window := s.ttl
	if createdAt, cErr := time.Parse(time.RFC3339Nano, createdStr); cErr == nil {
		if orig := exp.Sub(createdAt); orig > 0 && orig <= shortSessionTTL+time.Hour && s.ttl > shortSessionTTL+time.Hour {
			window = shortSessionTTL
		}
	}
	if exp.Sub(now) < (window*3)/4 {
		newExp := now.Add(window)
		if _, uErr := s.db.ExecContext(ctx,
			`UPDATE auth_sessions SET last_seen_at = ?, expires_at = ? WHERE id = ?`,
			now.Format(time.RFC3339Nano), newExp.Format(time.RFC3339Nano), id,
		); uErr == nil {
			exp = newExp
			refreshed = true
		}
	} else {
		// Throttle last_seen_at updates to at most once every 5 minutes to avoid write contention on every request.
		shouldUpdateSeen := true
		if lastSeenAt, lErr := time.Parse(time.RFC3339Nano, lastSeenStr); lErr == nil {
			shouldUpdateSeen = now.Sub(lastSeenAt) >= 5*time.Minute
		}
		if shouldUpdateSeen {
			_, _ = s.db.ExecContext(ctx, `UPDATE auth_sessions SET last_seen_at = ? WHERE id = ?`, now.Format(time.RFC3339Nano), id)
		}
	}
	return &Session{
		ID:        id,
		UserID:    userID,
		Token:     rawToken,
		CSRFToken: security.ComputeCSRFToken(rawToken, s.sessionSecret),
		ExpiresAt: exp,
		Refreshed: refreshed,
	}, &u, true
}

// PruneExpired removes expired sessions from SQLite.
func (s *SessionStore) PruneExpired(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at < ?`, time.Now().UTC().Format(time.RFC3339Nano))
	return err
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

// SessionFromRequest extracts the authenticated Session from a request context (nil when absent).
func SessionFromRequest(r *http.Request) *Session {
	if r == nil {
		return nil
	}
	if sess, ok := r.Context().Value(sessionCtxKey).(*Session); ok {
		return sess
	}
	return nil
}
