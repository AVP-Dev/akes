package hybrid

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

// ClientBridge represents a paired desktop/remote-client bridge record owned by one AKES user.
type ClientBridge struct {
	ID                  string        `json:"id"`
	UserID              string        `json:"user_id"`
	Name                string        `json:"name"`
	AllowedCapabilities CapabilitySet `json:"allowed_capabilities"`
	Status              string        `json:"status"` // "active" | "revoked"
	Connected           bool          `json:"connected"`
	ClientName          string        `json:"client_name,omitempty"`
	ClientOS            string        `json:"client_os,omitempty"`
	ClientArch          string        `json:"client_arch,omitempty"`
	EffectiveCaps       CapabilitySet `json:"effective_capabilities,omitempty"`
	Roots               []string      `json:"roots,omitempty"`
	AllowedCommands     []string      `json:"allowed_commands,omitempty"`
	LastSeenAt          string        `json:"last_seen_at,omitempty"`
	CreatedAt           string        `json:"created_at"`
	RevokedAt           string        `json:"revoked_at,omitempty"`
}

type liveSession struct {
	bridgeID  string
	userID    string
	ws        *WSConn
	hello     ClientHello
	effective CapabilitySet
	pendingMu sync.Mutex
	pending   map[string]chan CapabilityResponse
	closedCh  chan struct{}
	revokedCh chan struct{}
	onceClose sync.Once
}

func (s *liveSession) closeWithReason(err error) {
	s.onceClose.Do(func() {
		s.pendingMu.Lock()
		for id, ch := range s.pending {
			ch <- CapabilityResponse{OK: false, Error: err.Error()}
			close(ch)
			delete(s.pending, id)
		}
		s.pendingMu.Unlock()
		close(s.closedCh)
		_ = s.ws.Close()
	})
}

// BridgeManager manages paired Hybrid Mode client bridges, strict per-user isolation,
// RFC 6455 WebSocket sessions, capability intersection, and live revocation.
type BridgeManager struct {
	store    *storage.Store
	redactor *security.Redactor

	mu       sync.RWMutex
	sessions map[string]*liveSession // keyed by bridgeID
}

// NewBridgeManager initializes a BridgeManager backed by SQLite store.
func NewBridgeManager(store *storage.Store, redactor *security.Redactor) *BridgeManager {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	return &BridgeManager{
		store:    store,
		redactor: redactor,
		sessions: make(map[string]*liveSession),
	}
}

// PairBridge registers a new client bridge for userID and returns the single-display bearer token.
// All capabilities start disabled unless explicitly enabled by the pairing user.
func (m *BridgeManager) PairBridge(ctx context.Context, userID, name string, allowed CapabilitySet) (ClientBridge, string, error) {
	userID = strings.TrimSpace(userID)
	name = strings.TrimSpace(name)
	if userID == "" {
		return ClientBridge{}, "", errors.New("user_id is required")
	}
	if name == "" {
		name = "Desktop Client"
	}
	if len(name) > 128 {
		name = strings.TrimSpace(name[:128])
	}
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return ClientBridge{}, "", err
	}
	rawToken := TokenPrefix + hex.EncodeToString(rawBytes)
	tokenHash := hashBridgeToken(rawToken)
	m.redactor.AddSecrets(rawToken)

	capsJSON, err := json.Marshal(allowed)
	if err != nil {
		return ClientBridge{}, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	bridge := ClientBridge{
		ID:                  domain.NewID("brg"),
		UserID:              userID,
		Name:                name,
		AllowedCapabilities: allowed,
		Status:              "active",
		CreatedAt:           now,
	}

	_, err = m.store.DB().ExecContext(ctx,
		`INSERT INTO client_bridges(id, user_id, name, token_hash, allowed_capabilities_json, status, created_at)
		 VALUES (?, ?, ?, ?, ?, 'active', ?)`,
		bridge.ID, bridge.UserID, bridge.Name, tokenHash, string(capsJSON), bridge.CreatedAt,
	)
	if err != nil {
		return ClientBridge{}, "", err
	}
	m.store.RecordAudit(ctx, "hybrid", "pair_bridge", userID, "client_bridge", bridge.ID, "ok", map[string]any{
		"name":     bridge.Name,
		"fs_read":  allowed.FSRead,
		"fs_write": allowed.FSWrite,
		"cli_exec": allowed.CLIExec,
	})
	return bridge, rawToken, nil
}

// ListBridges lists paired bridges strictly scoped to userID.
func (m *BridgeManager) ListBridges(ctx context.Context, userID string) ([]ClientBridge, error) {
	rows, err := m.store.DB().QueryContext(ctx,
		`SELECT id, user_id, name, allowed_capabilities_json, status, last_seen_at, created_at, revoked_at
		 FROM client_bridges WHERE user_id = ? ORDER BY created_at DESC`,
		strings.TrimSpace(userID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	m.mu.RLock()
	defer m.mu.RUnlock()

	var out []ClientBridge
	for rows.Next() {
		var b ClientBridge
		var capsRaw string
		if err := rows.Scan(&b.ID, &b.UserID, &b.Name, &capsRaw, &b.Status, &b.LastSeenAt, &b.CreatedAt, &b.RevokedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsRaw), &b.AllowedCapabilities)
		if sess, ok := m.sessions[b.ID]; ok && sess.userID == userID {
			b.Connected = true
			b.ClientName = sess.hello.ClientName
			b.ClientOS = sess.hello.OS
			b.ClientArch = sess.hello.Arch
			b.EffectiveCaps = sess.effective
			b.Roots = append([]string(nil), sess.hello.Roots...)
			b.AllowedCommands = append([]string(nil), sess.hello.AllowedCommands...)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// RevokeBridge revokes a bridge belonging strictly to userID and terminates any active WebSocket session.
func (m *BridgeManager) RevokeBridge(ctx context.Context, userID, bridgeID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := m.store.DB().ExecContext(ctx,
		`UPDATE client_bridges SET status = 'revoked', revoked_at = ?
		 WHERE id = ? AND user_id = ? AND status = 'active'`,
		now, strings.TrimSpace(bridgeID), strings.TrimSpace(userID),
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrBridgeNotFound
	}

	m.mu.Lock()
	sess := m.sessions[bridgeID]
	if sess != nil {
		delete(m.sessions, bridgeID)
	}
	m.mu.Unlock()

	if sess != nil {
		_ = sess.ws.WriteEnvelope(BridgeEnvelope{Type: "revoke", Error: "bridge revoked by user"})
		select {
		case <-sess.revokedCh:
		default:
			close(sess.revokedCh)
		}
		sess.closeWithReason(ErrBridgeRevoked)
	}
	m.store.RecordAudit(ctx, "hybrid", "revoke_bridge", userID, "client_bridge", bridgeID, "ok", nil)
	return nil
}

// AuthenticateBridgeToken verifies a bearer token and returns the active owning bridge record.
func (m *BridgeManager) AuthenticateBridgeToken(ctx context.Context, rawToken string) (ClientBridge, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, TokenPrefix) || len(rawToken) < len(TokenPrefix)+32 {
		return ClientBridge{}, ErrBridgeUnauthorized
	}
	tokenHash := hashBridgeToken(rawToken)

	var b ClientBridge
	var capsRaw, userStatus string
	err := m.store.DB().QueryRowContext(ctx,
		`SELECT b.id, b.user_id, b.name, b.allowed_capabilities_json, b.status, b.last_seen_at, b.created_at, b.revoked_at, u.status
		 FROM client_bridges b
		 JOIN users u ON u.id = b.user_id
		 WHERE b.token_hash = ?`,
		tokenHash,
	).Scan(&b.ID, &b.UserID, &b.Name, &capsRaw, &b.Status, &b.LastSeenAt, &b.CreatedAt, &b.RevokedAt, &userStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return ClientBridge{}, ErrBridgeUnauthorized
	}
	if err != nil {
		return ClientBridge{}, err
	}
	if b.Status != "active" || userStatus != string(domain.UserStatusActive) {
		return ClientBridge{}, ErrBridgeRevoked
	}
	_ = json.Unmarshal([]byte(capsRaw), &b.AllowedCapabilities)
	return b, nil
}

// ServeBridgeWS handles WebSocket upgrade and lifetime message pumping for a paired client bridge.
func (m *BridgeManager) ServeBridgeWS(w http.ResponseWriter, r *http.Request) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		http.Error(w, "bearer token required", http.StatusUnauthorized)
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	bridge, err := m.AuthenticateBridgeToken(r.Context(), token)
	if err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, ErrBridgeRevoked) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}

	ws, err := AcceptWebSocket(w, r)
	if err != nil {
		http.Error(w, "websocket upgrade failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	helloCtx, helloCancel := context.WithTimeout(context.Background(), 10*time.Second)
	env, err := ws.ReadEnvelope(helloCtx)
	helloCancel()
	if err != nil || env.Type != "hello" {
		_ = ws.Close()
		return
	}
	var hello ClientHello
	if err := json.Unmarshal(env.Payload, &hello); err != nil {
		_ = ws.Close()
		return
	}

	effective := bridge.AllowedCapabilities.Intersect(hello.Capabilities)
	sess := &liveSession{
		bridgeID:  bridge.ID,
		userID:    bridge.UserID,
		ws:        ws,
		hello:     hello,
		effective: effective,
		pending:   make(map[string]chan CapabilityResponse),
		closedCh:  make(chan struct{}),
		revokedCh: make(chan struct{}),
	}

	m.mu.Lock()
	old := m.sessions[bridge.ID]
	m.sessions[bridge.ID] = sess
	m.mu.Unlock()
	if old != nil {
		old.closeWithReason(errors.New("replaced by newer client connection"))
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = m.store.DB().Exec(`UPDATE client_bridges SET last_seen_at = ? WHERE id = ?`, now, bridge.ID)

	defer func() {
		m.mu.Lock()
		if cur, ok := m.sessions[bridge.ID]; ok && cur == sess {
			delete(m.sessions, bridge.ID)
		}
		m.mu.Unlock()
		sess.closeWithReason(ErrBridgeOffline)
	}()

	for {
		readCtx, readCancel := context.WithTimeout(context.Background(), 90*time.Second)
		msg, err := ws.ReadEnvelope(readCtx)
		readCancel()
		if err != nil {
			return
		}
		switch msg.Type {
		case "ping":
			_ = ws.WriteEnvelope(BridgeEnvelope{Type: "pong", RequestID: msg.RequestID})
		case "cap_response":
			var resp CapabilityResponse
			if len(msg.Payload) > 0 {
				if uErr := json.Unmarshal(msg.Payload, &resp); uErr != nil {
					resp = CapabilityResponse{OK: false, Error: "invalid client response payload"}
				}
			} else if msg.Error != "" {
				resp = CapabilityResponse{OK: false, Error: msg.Error}
			}
			sess.pendingMu.Lock()
			ch := sess.pending[msg.RequestID]
			delete(sess.pending, msg.RequestID)
			sess.pendingMu.Unlock()
			if ch != nil {
				ch <- resp
				close(ch)
			}
		}
	}
}

// Invoke dispatches a CapabilityRequest strictly to an active bridge owned by userID.
func (m *BridgeManager) Invoke(ctx context.Context, userID, bridgeID string, req CapabilityRequest) (CapabilityResponse, error) {
	userID = strings.TrimSpace(userID)
	bridgeID = strings.TrimSpace(bridgeID)
	if userID == "" {
		return CapabilityResponse{}, ErrBridgeUnauthorized
	}

	sess, err := m.resolveUserSession(userID, bridgeID)
	if err != nil {
		return CapabilityResponse{}, err
	}

	// Re-verify live DB status and user active status before dispatching to catch revocation or blocked user accounts immediately.
	var status, userStatus string
	if dbErr := m.store.DB().QueryRowContext(ctx,
		`SELECT b.status, u.status FROM client_bridges b JOIN users u ON u.id = b.user_id WHERE b.id = ? AND b.user_id = ?`,
		sess.bridgeID, userID,
	).Scan(&status, &userStatus); dbErr != nil || status != "active" || userStatus != string(domain.UserStatusActive) {
		return CapabilityResponse{}, ErrBridgeRevoked
	}

	switch req.Operation {
	case "fs.list", "fs.read":
		if !sess.effective.FSRead {
			return CapabilityResponse{}, fmt.Errorf("%w: %s is disabled for bridge %s", ErrCapabilityDisabled, req.Operation, sess.bridgeID)
		}
	case "fs.write":
		if !sess.effective.FSWrite {
			return CapabilityResponse{}, fmt.Errorf("%w: fs.write is disabled for bridge %s", ErrCapabilityDisabled, sess.bridgeID)
		}
	case "cli.exec":
		if !sess.effective.CLIExec {
			return CapabilityResponse{}, fmt.Errorf("%w: cli.exec is disabled for bridge %s", ErrCapabilityDisabled, sess.bridgeID)
		}
	default:
		return CapabilityResponse{}, fmt.Errorf("unsupported client operation %q", req.Operation)
	}

	reqID := domain.NewID("hreq")
	payload, err := json.Marshal(req)
	if err != nil {
		return CapabilityResponse{}, err
	}
	waitCh := make(chan CapabilityResponse, 1)
	sess.pendingMu.Lock()
	select {
	case <-sess.closedCh:
		sess.pendingMu.Unlock()
		return CapabilityResponse{}, ErrBridgeOffline
	default:
	}
	sess.pending[reqID] = waitCh
	sess.pendingMu.Unlock()

	if err := sess.ws.WriteEnvelope(BridgeEnvelope{
		Type:      "cap_request",
		RequestID: reqID,
		Payload:   payload,
	}); err != nil {
		sess.pendingMu.Lock()
		delete(sess.pending, reqID)
		sess.pendingMu.Unlock()
		return CapabilityResponse{}, ErrBridgeOffline
	}

	select {
	case resp := <-waitCh:
		return resp, nil
	case <-sess.revokedCh:
		return CapabilityResponse{}, ErrBridgeRevoked
	case <-sess.closedCh:
		return CapabilityResponse{}, ErrBridgeOffline
	case <-ctx.Done():
		sess.pendingMu.Lock()
		delete(sess.pending, reqID)
		sess.pendingMu.Unlock()
		return CapabilityResponse{}, ctx.Err()
	}
}

func (m *BridgeManager) resolveUserSession(userID, bridgeID string) (*liveSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if bridgeID != "" {
		sess, ok := m.sessions[bridgeID]
		if !ok || sess.userID != userID {
			return nil, ErrBridgeNotFound
		}
		return sess, nil
	}

	var matched *liveSession
	var count int
	for _, sess := range m.sessions {
		if sess.userID == userID {
			matched = sess
			count++
		}
	}
	if count == 0 {
		return nil, ErrBridgeOffline
	}
	if count > 1 {
		return nil, errors.New("multiple active client bridges connected; specify bridge_id")
	}
	return matched, nil
}

// Close closes all active WebSocket bridge connections during server shutdown.
func (m *BridgeManager) Close() {
	m.mu.Lock()
	all := make([]*liveSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range all {
		s.closeWithReason(errors.New("server shutting down"))
	}
}

func hashBridgeToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
