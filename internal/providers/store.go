package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/usage"
)

var (
	ErrConnectionNotFound = errors.New("provider connection not found")
	ErrConnectionExists   = errors.New("provider connection with this name already exists")
)

type CapState string

const (
	CapUnknown     CapState = "unknown"
	CapSupported   CapState = "supported"
	CapUnsupported CapState = "unsupported"
)

// Capabilities tracks verified vs unknown capabilities for a connection/model.
type Capabilities struct {
	Chat             CapState `json:"chat"`
	Streaming        CapState `json:"streaming"`
	Tools            CapState `json:"tools"`
	StructuredOutput CapState `json:"structured_output"`
	Vision           CapState `json:"vision"`
	UsageMetadata    CapState `json:"usage_metadata"`
}

func defaultCapabilities() Capabilities {
	return Capabilities{
		Chat:             CapUnknown,
		Streaming:        CapUnknown,
		Tools:            CapUnknown,
		StructuredOutput: CapUnknown,
		Vision:           CapUnknown,
		UsageMetadata:    CapUnknown,
	}
}

// Connection represents a user-owned provider connection (never exposes raw secret).
type Connection struct {
	ID                  string       `json:"id"`
	UserID              string       `json:"user_id"`
	Name                string       `json:"name"`
	Kind                string       `json:"kind"` // "cloud_api", "local", "subscription"
	ProviderPreset      string       `json:"provider_preset"`
	Protocol            string       `json:"protocol"`
	BaseURL             string       `json:"base_url"`
	ModelID             string       `json:"model_id"`
	ModelVerified       bool         `json:"model_verified"`
	AuthMode            string       `json:"auth_mode"` // "none", "env_ref", "vault_secret", "oauth", "cli_delegated"
	CredentialRef       string       `json:"credential_ref,omitempty"`
	HasCredential       bool         `json:"has_credential"`
	TimeoutSeconds      int          `json:"timeout_seconds"`
	ContextLimit        int          `json:"context_limit"`
	MaxOutputTokens     int          `json:"max_output_tokens"`
	Temperature         float64      `json:"temperature"`
	UseTemperature      bool         `json:"use_temperature"`
	IsPaid              bool         `json:"is_paid"`
	Enabled             bool         `json:"enabled"`
	AllowPrivateNetwork bool         `json:"allow_private_network"`
	Capabilities        Capabilities `json:"capabilities"`
	Status              string       `json:"status"`
	LastCheckedAt       string       `json:"last_checked_at,omitempty"`
	LastError           string       `json:"last_error,omitempty"`
	KnownLimits         string       `json:"known_limits,omitempty"`
	CreatedAt           string       `json:"created_at"`
	UpdatedAt           string       `json:"updated_at"`
}

// RoleProfile binds a role (or executor) to a connection/model at user/project/conversation/task scope.
type RoleProfile struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	ScopeType    string `json:"scope_type"` // "user", "project", "conversation", "task"
	ScopeID      string `json:"scope_id"`
	RoleName     string `json:"role_name"` // "conversation", "supervisor", "writer", "critic", "memory", "vision", "asr", "text_norm", "executor"
	ConnectionID string `json:"connection_id"`
	ModelID      string `json:"model_id"`
	ExecutorName string `json:"executor_name"`
	UpdatedAt    string `json:"updated_at"`
}

// Store manages per-user provider connections, encrypted credentials, and role profiles.
type Store struct {
	db          *storage.Store
	vault       *security.Vault
	redactor    *security.Redactor
	allowlistFn func() []string
	quotaHook   func(ctx context.Context, userID, connID, status string)
	usage       *usage.Store
}

// NewStore creates a provider Store.
func NewStore(db *storage.Store, vault *security.Vault, redactor *security.Redactor) *Store {
	return &Store{db: db, vault: vault, redactor: redactor}
}

// SetLocalAllowlistProvider registers a callback returning the current admin-approved local endpoints.
func (s *Store) SetLocalAllowlistProvider(fn func() []string) {
	s.allowlistFn = fn
}

// SetQuotaHook registers a callback invoked during connection checks to record observed quota availability.
func (s *Store) SetQuotaHook(fn func(ctx context.Context, userID, connID, status string)) {
	s.quotaHook = fn
}

// SetRequestUsage accounts for authenticated NVIDIA catalog requests.
func (s *Store) SetRequestUsage(store *usage.Store) {
	s.usage = store
}

// CreateConnectionInput configures a new connection.
type CreateConnectionInput struct {
	Name                string
	Kind                string
	ProviderPreset      string
	Protocol            string
	BaseURL             string
	ModelID             string
	APIKeyEnv           string
	SecretValue         string
	TimeoutSeconds      int
	ContextLimit        int
	MaxOutputTokens     int
	Temperature         *float64
	UseTemperature      bool
	IsPaid              bool
	AllowPrivateNetwork bool
	KnownLimits         string
	Capabilities        *Capabilities
}

// CreateConnection validates and persists a user-owned provider connection.
func (s *Store) CreateConnection(ctx context.Context, in CreateConnectionInput) (Connection, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Connection{}, errors.New("authenticated user context required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Connection{}, errors.New("connection name is required")
	}
	kind := strings.TrimSpace(in.Kind)
	if kind != "cloud_api" && kind != "local" && kind != "subscription" {
		return Connection{}, fmt.Errorf("invalid connection kind: %s", kind)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if baseURL != "" {
		allowPriv := in.AllowPrivateNetwork || kind == "local"
		if _, err := security.ValidateOutboundURL(baseURL, security.OutboundPolicy{
			AllowPrivateNetwork: allowPriv,
			AllowPlainHTTP:      kind == "local",
		}); err != nil {
			return Connection{}, err
		}
	}

	authMode := "none"
	credRef := ""
	if envName := strings.TrimSpace(in.APIKeyEnv); envName != "" {
		authMode = "env_ref"
		credRef = "env:" + envName
	} else if raw := strings.TrimSpace(in.SecretValue); raw != "" {
		if s.vault == nil {
			return Connection{}, security.ErrVaultUnavailable
		}
		credID := domain.NewID("cred")
		nonce, ct, err := s.vault.Seal(raw, userID+":"+credID)
		if err != nil {
			return Connection{}, err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := s.db.DB().ExecContext(ctx,
			`INSERT INTO encrypted_credentials(id, user_id, nonce_b64, ciphertext_b64, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			credID, userID, nonce, ct, now, now,
		); err != nil {
			return Connection{}, err
		}
		if s.redactor != nil {
			s.redactor.AddSecrets(raw)
		}
		authMode = "vault_secret"
		credRef = "vault:" + credID
	}

	if in.TimeoutSeconds <= 0 {
		in.TimeoutSeconds = 120
	}
	if in.ContextLimit <= 0 {
		in.ContextLimit = 32768
	}
	if in.MaxOutputTokens <= 0 {
		in.MaxOutputTokens = 4096
	}
	protocol := strings.TrimSpace(in.Protocol)
	if protocol == "" {
		protocol = "openai-compatible"
	}
	preset := strings.TrimSpace(in.ProviderPreset)
	if preset == "" {
		preset = "custom"
	}

	caps := defaultCapabilities()
	if in.Capabilities != nil {
		caps = *in.Capabilities
	}
	capsJSON, _ := json.Marshal(caps)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := domain.NewID("conn")
	allowPrivInt := 0
	if in.AllowPrivateNetwork || kind == "local" {
		allowPrivInt = 1
	}
	isPaidInt := 0
	if in.IsPaid {
		isPaidInt = 1
	}

	temperature := 0.2
	if in.Temperature != nil {
		temperature = *in.Temperature
	}
	useTemperature := 0
	if in.UseTemperature {
		useTemperature = 1
	}
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO provider_connections(
			id, user_id, name, kind, provider_preset, protocol, base_url, model_id, model_verified,
			auth_mode, credential_ref, timeout_seconds, context_limit, max_output_tokens,
			temperature, use_temperature, is_paid, enabled, allow_private_network,
			capabilities_json, status, known_limits, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 'untested', ?, ?, ?)`,
		id, userID, name, kind, preset, protocol, baseURL, strings.TrimSpace(in.ModelID),
		authMode, credRef, in.TimeoutSeconds, in.ContextLimit, in.MaxOutputTokens,
		temperature, useTemperature, isPaidInt, allowPrivInt, string(capsJSON), strings.TrimSpace(in.KnownLimits), now, now,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return Connection{}, ErrConnectionExists
		}
		return Connection{}, err
	}
	s.db.RecordAudit(ctx, "providers", "create_connection", userID, "provider_connection", id, "ok", map[string]any{"kind": kind, "preset": preset})
	return s.GetConnection(ctx, id)
}

// GetConnection fetches a connection scoped to the current user.
func (s *Store) GetConnection(ctx context.Context, id string) (Connection, error) {
	userID := domain.UserIDFromContext(ctx)
	return s.scanOne(ctx, `
		SELECT id, user_id, name, kind, provider_preset, protocol, base_url, model_id, model_verified,
		       auth_mode, credential_ref, timeout_seconds, context_limit, max_output_tokens,
		       temperature, use_temperature, is_paid, enabled, allow_private_network,
		       capabilities_json, status, last_checked_at, last_error, known_limits, created_at, updated_at
		FROM provider_connections WHERE id = ? AND user_id = ?`, id, userID)
}

// ListConnections lists all connections belonging to the current user.
func (s *Store) ListConnections(ctx context.Context) ([]Connection, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.db.DB().QueryContext(ctx, `
		SELECT id, user_id, name, kind, provider_preset, protocol, base_url, model_id, model_verified,
		       auth_mode, credential_ref, timeout_seconds, context_limit, max_output_tokens,
		       temperature, use_temperature, is_paid, enabled, allow_private_network,
		       capabilities_json, status, last_checked_at, last_error, known_limits, created_at, updated_at
		FROM provider_connections WHERE user_id = ? ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateConnectionInput configures editable fields of an existing connection.
type UpdateConnectionInput struct {
	Name                string
	BaseURL             string
	ModelID             string
	AuthMode            string
	TimeoutSeconds      int
	ContextLimit        int
	MaxOutputTokens     int
	Temperature         *float64
	UseTemperature      *bool
	IsPaid              bool
	AllowPrivateNetwork bool
	Capabilities        *Capabilities
}

// UpdateConnection updates an existing connection owned by the current user without exposing or wiping vault credentials.
func (s *Store) UpdateConnection(ctx context.Context, id string, in UpdateConnectionInput) (Connection, error) {
	cur, err := s.GetConnection(ctx, id)
	if err != nil {
		return Connection{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = cur.Name
	}
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if baseURL == "" {
		baseURL = cur.BaseURL
	}
	modelID := strings.TrimSpace(in.ModelID)
	if modelID == "" {
		modelID = cur.ModelID
	}
	authMode := strings.TrimSpace(in.AuthMode)
	if authMode == "" {
		authMode = cur.AuthMode
	}
	timeout := in.TimeoutSeconds
	if timeout <= 0 {
		timeout = cur.TimeoutSeconds
	}
	ctxLim := in.ContextLimit
	if ctxLim <= 0 {
		ctxLim = cur.ContextLimit
	}
	maxOut := in.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = cur.MaxOutputTokens
	}
	temperature := cur.Temperature
	if in.Temperature != nil {
		temperature = *in.Temperature
	}
	useTemperature := cur.UseTemperature
	if in.UseTemperature != nil {
		useTemperature = *in.UseTemperature
	}
	useTemperatureInt := 0
	if useTemperature {
		useTemperatureInt = 1
	}
	caps := cur.Capabilities
	if in.Capabilities != nil {
		caps = *in.Capabilities
	}
	capsJSON, _ := json.Marshal(caps)
	isPaid := 0
	if in.IsPaid {
		isPaid = 1
	}
	allowPriv := 0
	if in.AllowPrivateNetwork || cur.Kind == "local" {
		allowPriv = 1
	}
	policy := security.OutboundPolicy{
		AllowPrivateNetwork: allowPriv != 0,
		AllowPlainHTTP:      allowPriv != 0,
	}
	if _, err := security.ValidateOutboundURL(baseURL, policy); err != nil {
		return Connection{}, err
	}
	userID := domain.UserIDFromContext(ctx)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.DB().ExecContext(ctx, `
		UPDATE provider_connections
		SET name = ?, base_url = ?, model_id = ?, auth_mode = ?, timeout_seconds = ?, context_limit = ?, max_output_tokens = ?,
			temperature = ?, use_temperature = ?,
			is_paid = ?, allow_private_network = ?, capabilities_json = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		name, baseURL, modelID, authMode, timeout, ctxLim, maxOut, temperature, useTemperatureInt, isPaid, allowPriv, string(capsJSON), now, id, userID,
	)
	if err != nil {
		return Connection{}, err
	}
	return s.GetConnection(ctx, id)
}

// SetEnabled enables or disables a user's connection.
func (s *Store) SetEnabled(ctx context.Context, id string, enabled bool) error {
	userID := domain.UserIDFromContext(ctx)
	en := 0
	if enabled {
		en = 1
	}
	res, err := s.db.DB().ExecContext(ctx,
		`UPDATE provider_connections SET enabled = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		en, time.Now().UTC().Format(time.RFC3339Nano), id, userID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConnectionNotFound
	}
	return nil
}

// RotateCredential updates a connection's credential without returning the old secret.
func (s *Store) RotateCredential(ctx context.Context, id, apiKeyEnv, rawAPIKey string) error {
	userID := domain.UserIDFromContext(ctx)
	conn, err := s.GetConnection(ctx, id)
	if err != nil {
		return err
	}
	authMode := "none"
	credRef := ""
	if envName := strings.TrimSpace(apiKeyEnv); envName != "" {
		authMode = "env_ref"
		credRef = "env:" + envName
	} else if raw := strings.TrimSpace(rawAPIKey); raw != "" {
		if s.vault == nil {
			return security.ErrVaultUnavailable
		}
		credID := domain.NewID("cred")
		nonce, ct, err := s.vault.Seal(raw, userID+":"+credID)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := s.db.DB().ExecContext(ctx,
			`INSERT INTO encrypted_credentials(id, user_id, nonce_b64, ciphertext_b64, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			credID, userID, nonce, ct, now, now,
		); err != nil {
			return err
		}
		if s.redactor != nil {
			s.redactor.AddSecrets(raw)
		}
		authMode = "vault_secret"
		credRef = "vault:" + credID
	}
	if strings.HasPrefix(conn.CredentialRef, "vault:") {
		oldCredID := strings.TrimPrefix(conn.CredentialRef, "vault:")
		_, _ = s.db.DB().ExecContext(ctx, `DELETE FROM encrypted_credentials WHERE id = ? AND user_id = ?`, oldCredID, userID)
	}
	_, err = s.db.DB().ExecContext(ctx,
		`UPDATE provider_connections SET auth_mode = ?, credential_ref = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		authMode, credRef, time.Now().UTC().Format(time.RFC3339Nano), id, userID,
	)
	if err == nil {
		s.db.RecordAudit(ctx, "providers", "rotate_credential", userID, "provider_connection", id, "ok", map[string]any{"auth_mode": authMode})
	}
	return err
}

// DeleteConnection deletes a connection and its vault secret, returning the count of dependent role profiles cleared.
func (s *Store) DeleteConnection(ctx context.Context, id string) (int, error) {
	userID := domain.UserIDFromContext(ctx)
	conn, err := s.GetConnection(ctx, id)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `UPDATE role_profiles SET connection_id = '' WHERE user_id = ? AND connection_id = ?`, userID, id)
	if err != nil {
		return 0, err
	}
	depCount, _ := res.RowsAffected()

	if strings.HasPrefix(conn.CredentialRef, "vault:") {
		credID := strings.TrimPrefix(conn.CredentialRef, "vault:")
		_, _ = tx.ExecContext(ctx, `DELETE FROM encrypted_credentials WHERE id = ? AND user_id = ?`, credID, userID)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM provider_connections WHERE id = ? AND user_id = ?`, id, userID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.db.RecordAudit(ctx, "providers", "delete_connection", userID, "provider_connection", id, "ok", map[string]any{"cleared_profiles": depCount})
	return int(depCount), nil
}

// ResolveAPIKey resolves the server-side API key for conn without exposing it to callers/UI.
func (s *Store) ResolveAPIKey(ctx context.Context, conn Connection) (string, error) {
	switch conn.AuthMode {
	case "none", "":
		return "", nil
	case "env_ref":
		envName := strings.TrimPrefix(conn.CredentialRef, "env:")
		val := strings.TrimSpace(os.Getenv(envName))
		if val == "" {
			return "", fmt.Errorf("environment variable %s is empty", envName)
		}
		return val, nil
	case "vault_secret":
		if s.vault == nil {
			return "", security.ErrVaultUnavailable
		}
		credID := strings.TrimPrefix(conn.CredentialRef, "vault:")
		var nonce, ct string
		err := s.db.DB().QueryRowContext(ctx,
			`SELECT nonce_b64, ciphertext_b64 FROM encrypted_credentials WHERE id = ? AND user_id = ?`,
			credID, conn.UserID,
		).Scan(&nonce, &ct)
		if err != nil {
			return "", fmt.Errorf("load encrypted credential: %w", err)
		}
		return s.vault.Open(nonce, ct, conn.UserID+":"+credID)
	default:
		return "", fmt.Errorf("unsupported auth_mode %s for API key resolution", conn.AuthMode)
	}
}

// ModelInfo describes a model returned by a provider's /models catalog endpoint.
type ModelInfo struct {
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`
	IsFree          *bool  `json:"is_free,omitempty"`
	PricingKnown    bool   `json:"pricing_known"`
	PromptPrice     string `json:"prompt_price,omitempty"`
	CompletionPrice string `json:"completion_price,omitempty"`
	ContextLength   int    `json:"context_length,omitempty"`
	Available       bool   `json:"available"`
}

// CheckConnection performs a non-paid configuration + /models endpoint check (using SSRF-safe HTTP client).
func (s *Store) CheckConnection(ctx context.Context, id string) (Connection, []string, error) {
	conn, catalog, err := s.CheckConnectionCatalog(ctx, id)
	if err != nil {
		return conn, nil, err
	}
	models := make([]string, 0, len(catalog))
	for _, m := range catalog {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}
	return conn, models, nil
}

// CheckConnectionCatalog performs a non-paid /models check and extracts model metadata (including free/paid pricing when available).
func (s *Store) CheckConnectionCatalog(ctx context.Context, id string) (Connection, []ModelInfo, error) {
	userID := domain.UserIDFromContext(ctx)
	conn, err := s.GetConnection(ctx, id)
	if err != nil {
		return Connection{}, nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	updateStatus := func(status, errMsg string, verified bool) {
		vInt := 0
		if verified {
			vInt = 1
		}
		safeErr := errMsg
		if s.redactor != nil {
			safeErr = s.redactor.Redact(errMsg)
		}
		_, _ = s.db.DB().ExecContext(ctx,
			`UPDATE provider_connections SET status = ?, last_checked_at = ?, last_error = ?, model_verified = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
			status, now, safeErr, vInt, now, id, userID,
		)
	}

	if conn.BaseURL == "" {
		updateStatus("unavailable", "base_url is not configured", false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, errors.New("base_url is not configured")
	}
	var allowedLocal []string
	enforceAllowlist := false
	if s.allowlistFn != nil {
		allowedLocal = s.allowlistFn()
		enforceAllowlist = true
	}
	policy := security.OutboundPolicy{
		AllowPrivateNetwork:   conn.AllowPrivateNetwork || conn.Kind == "local",
		AllowPlainHTTP:        conn.Kind == "local" || conn.AllowPrivateNetwork,
		EnforceLocalAllowlist: enforceAllowlist,
		AllowedLocalEndpoints: allowedLocal,
		Timeout:               10 * time.Second,
	}
	if _, err := security.ValidateOutboundURL(conn.BaseURL, policy); err != nil {
		updateStatus("unavailable", err.Error(), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, err
	}

	apiKey, keyErr := s.ResolveAPIKey(ctx, conn)
	if keyErr != nil && conn.AuthMode != "none" {
		updateStatus("auth_required", keyErr.Error(), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, keyErr
	}

	cli := security.NewSafeHTTPClient(policy)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(conn.BaseURL, "/")+"/models", nil)
	if err != nil {
		updateStatus("unavailable", err.Error(), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	var finish func(*http.Response, error)
	if s.usage != nil && providerhttp.NVIDIAHost(req.URL.Hostname()) {
		id, budget, err := s.usage.ReserveBudget(ctx, conn.ID, "unknown")
		if err != nil {
			return conn, nil, err
		}
		if !budget.Allowed {
			return conn, nil, errors.New("provider catalog request budget exceeded")
		}
		callCtx, attempts := s.usage.TrackProviderRequest(ctx, conn.ID, 0)
		req = req.WithContext(callCtx)
		start := time.Now()
		finish = func(resp *http.Response, err error) {
			code := ""
			if err != nil || resp.StatusCode >= 400 {
				code = "catalog_check_failed"
			}
			s.usage.CompleteProviderRequest(ctx, id, *attempts, usage.Event{
				ConnectionID: conn.ID, ProviderPreset: conn.ProviderPreset, ModelID: conn.ModelID,
				RoleName: "provider_check", LatencyMS: time.Since(start).Milliseconds(), ErrorCode: code,
			})
		}
	}
	resp, err := cli.Do(req)
	if finish != nil {
		defer finish(resp, err)
	}
	if err != nil {
		updateStatus("unavailable", err.Error(), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, err
	}
	defer resp.Body.Close()

	if s.quotaHook != nil {
		qStatus := "unsupported"
		if resp.StatusCode == http.StatusTooManyRequests {
			qStatus = "locally_observed"
		}
		s.quotaHook(ctx, conn.UserID, conn.ID, qStatus)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		updateStatus("auth_required", fmt.Sprintf("HTTP %d", resp.StatusCode), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, fmt.Errorf("auth failed: HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		updateStatus("rate_limited", "HTTP 429 rate limited", false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, errors.New("rate limited (HTTP 429)")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		updateStatus("unavailable", fmt.Sprintf("HTTP %d from /models", resp.StatusCode), false)
		c, _ := s.GetConnection(ctx, id)
		return c, nil, fmt.Errorf("endpoint returned HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data []struct {
			ID               string `json:"id"`
			Name             string `json:"name"`
			ContextLength    int    `json:"context_length"`
			MaxModelLen      int    `json:"max_model_len"`
			ContextWindow    int    `json:"context_window"`
			MaxContextLength int    `json:"max_context_length"`
			IsFree           *bool  `json:"is_free"`
			Pricing          *struct {
				Prompt     json.RawMessage `json:"prompt"`
				Completion json.RawMessage `json:"completion"`
				Input      json.RawMessage `json:"input"`
				Output     json.RawMessage `json:"output"`
			} `json:"pricing"`
		} `json:"data"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	_ = json.Unmarshal(body, &parsed)
	var models []ModelInfo
	verified := false
	for _, m := range parsed.Data {
		if m.ID == "" {
			continue
		}
		if m.ID == conn.ModelID {
			verified = true
		}
		ctxLen := m.ContextLength
		if ctxLen <= 0 {
			ctxLen = m.MaxModelLen
		}
		if ctxLen <= 0 {
			ctxLen = m.ContextWindow
		}
		if ctxLen <= 0 {
			ctxLen = m.MaxContextLength
		}
		info := ModelInfo{
			ID:            m.ID,
			Name:          strings.TrimSpace(m.Name),
			ContextLength: ctxLen,
			Available:     true,
		}
		if m.IsFree != nil {
			v := *m.IsFree
			info.IsFree = &v
			info.PricingKnown = true
		}
		if m.Pricing != nil {
			promptRaw := firstNonEmptyRaw(m.Pricing.Prompt, m.Pricing.Input)
			compRaw := firstNonEmptyRaw(m.Pricing.Completion, m.Pricing.Output)
			pVal, pOK := parsePriceFloat(promptRaw)
			cVal, cOK := parsePriceFloat(compRaw)
			if pOK || cOK {
				info.PricingKnown = true
				if pOK {
					info.PromptPrice = formatPricePerToken(pVal)
				}
				if cOK {
					info.CompletionPrice = formatPricePerToken(cVal)
				}
				isFree := (!pOK || pVal == 0) && (!cOK || cVal == 0)
				info.IsFree = &isFree
			}
		}
		if info.IsFree == nil && (strings.HasSuffix(strings.ToLower(m.ID), ":free") || strings.Contains(strings.ToLower(m.Name), "(free)")) {
			isFree := true
			info.IsFree = &isFree
			info.PricingKnown = true
		}
		if info.IsFree == nil && conn.Kind == "local" {
			isFree := true
			info.IsFree = &isFree
		}
		models = append(models, info)
	}
	updateStatus("available", "", verified)
	if len(models) > 0 {
		_ = s.SaveProviderCatalog(ctx, id, models)
	}
	c, _ := s.GetConnection(ctx, id)
	return c, models, nil
}

func firstNonEmptyRaw(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 && string(a) != "null" {
		return a
	}
	return b
}

func parsePriceFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f, true
	}
	return 0, false
}

func formatPricePerToken(perToken float64) string {
	if perToken <= 0 {
		return "0"
	}
	perMillion := perToken * 1e6
	if perMillion >= 0.01 {
		return fmt.Sprintf("$%.2f/1M", perMillion)
	}
	return fmt.Sprintf("$%.4f/1M", perMillion)
}

// SetRoleProfile upserts a role profile at user, project, conversation, or task scope.
func (s *Store) SetRoleProfile(ctx context.Context, scopeType, scopeID, roleName, connectionID, modelID, executorName string) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return errors.New("authenticated user context required")
	}
	if scopeType == "" {
		scopeType = "user"
	}
	if scopeType == "user" {
		scopeID = ""
	}
	if connectionID != "" && modelID == "" && (roleName == "vision" || roleName == "asr" || roleName == "text_norm") {
		conn, err := s.GetConnection(ctx, connectionID)
		if err != nil {
			return err
		}
		modelID = conn.ModelID
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO role_profiles(id, user_id, scope_type, scope_id, role_name, connection_id, model_id, executor_name, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, scope_type, scope_id, role_name)
		DO UPDATE SET connection_id = excluded.connection_id, model_id = excluded.model_id, executor_name = excluded.executor_name, updated_at = excluded.updated_at`,
		domain.NewID("rp"), userID, scopeType, scopeID, roleName, strings.TrimSpace(connectionID), strings.TrimSpace(modelID), strings.TrimSpace(executorName), now,
	)
	return err
}

// ListRoleProfiles returns all role profiles for the current user.
func (s *Store) ListRoleProfiles(ctx context.Context) ([]RoleProfile, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.db.DB().QueryContext(ctx, `
		SELECT id, user_id, scope_type, scope_id, role_name, connection_id, model_id, executor_name, updated_at
		FROM role_profiles WHERE user_id = ? ORDER BY scope_type, role_name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoleProfile
	for rows.Next() {
		var rp RoleProfile
		if err := rows.Scan(&rp.ID, &rp.UserID, &rp.ScopeType, &rp.ScopeID, &rp.RoleName, &rp.ConnectionID, &rp.ModelID, &rp.ExecutorName, &rp.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, rp)
	}
	return out, rows.Err()
}

// ResolveEffectiveRole resolves the active RoleProfile following Task -> Conversation -> Project -> User defaults.
func (s *Store) ResolveEffectiveRole(ctx context.Context, roleName, projectID, convID, taskID string) (RoleProfile, bool, error) {
	userID := domain.UserIDFromContext(ctx)
	candidates := []struct {
		st string
		id string
	}{}
	if taskID != "" {
		candidates = append(candidates, struct{ st, id string }{"task", taskID})
	}
	if convID != "" {
		candidates = append(candidates, struct{ st, id string }{"conversation", convID})
	}
	if projectID != "" {
		candidates = append(candidates, struct{ st, id string }{"project", projectID})
	}
	candidates = append(candidates, struct{ st, id string }{"user", ""})

	for _, c := range candidates {
		var rp RoleProfile
		err := s.db.DB().QueryRowContext(ctx, `
			SELECT id, user_id, scope_type, scope_id, role_name, connection_id, model_id, executor_name, updated_at
			FROM role_profiles
			WHERE user_id = ? AND scope_type = ? AND scope_id = ? AND role_name = ?`,
			userID, c.st, c.id, roleName,
		).Scan(&rp.ID, &rp.UserID, &rp.ScopeType, &rp.ScopeID, &rp.RoleName, &rp.ConnectionID, &rp.ModelID, &rp.ExecutorName, &rp.UpdatedAt)
		if err == nil && (rp.ConnectionID != "" || rp.ExecutorName != "" || rp.ModelID != "") {
			return rp, true, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RoleProfile{}, false, err
		}
	}
	return RoleProfile{}, false, nil
}

// MigrateLegacyLLMConfig idempotently imports an existing explicit config.LLM into provider_connections for userID.
// Does nothing on clean installs where BaseURL/ModelID are empty.
func (s *Store) MigrateLegacyLLMConfig(ctx context.Context, userID string, cfg *config.Config) error {
	if cfg == nil || strings.TrimSpace(cfg.LLM.Chat.BaseURL) == "" || strings.TrimSpace(cfg.LLM.Chat.ModelID) == "" {
		return nil
	}
	userCtx := domain.WithUser(ctx, &domain.User{ID: userID})
	existing, err := s.ListConnections(userCtx)
	if err != nil || len(existing) > 0 {
		return err
	}
	preset := "custom"
	if strings.Contains(cfg.LLM.Chat.BaseURL, "nvidia.com") {
		preset = "nvidia"
	} else if strings.Contains(cfg.LLM.Chat.BaseURL, "openai.com") {
		preset = "openai"
	}
	conn, err := s.CreateConnection(userCtx, CreateConnectionInput{
		Name:            "Migrated Chat Provider",
		Kind:            "cloud_api",
		ProviderPreset:  preset,
		Protocol:        "openai-compatible",
		BaseURL:         cfg.LLM.Chat.BaseURL,
		ModelID:         cfg.LLM.Chat.ModelID,
		APIKeyEnv:       cfg.LLM.Chat.APIKeyEnv,
		SecretValue:     cfg.LLM.Chat.APIKey,
		TimeoutSeconds:  cfg.LLM.Chat.TimeoutSeconds,
		ContextLimit:    cfg.LLM.Chat.ContextLimit,
		MaxOutputTokens: cfg.LLM.Chat.MaxOutputTokens,
		IsPaid:          cfg.LLM.Chat.IsPaid,
	})
	if err != nil {
		return err
	}
	return s.SetRoleProfile(userCtx, "user", "", "conversation", conn.ID, conn.ModelID, "")
}

type rowScanner interface {
	Scan(dest ...any) error
}

func (s *Store) scanOne(ctx context.Context, query string, args ...any) (Connection, error) {
	row := s.db.DB().QueryRowContext(ctx, query, args...)
	c, err := scanRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrConnectionNotFound
	}
	return c, err
}

func scanRow(r rowScanner) (Connection, error) {
	var c Connection
	var capsJ string
	var mv, ut, ip, en, ap int
	err := r.Scan(
		&c.ID, &c.UserID, &c.Name, &c.Kind, &c.ProviderPreset, &c.Protocol, &c.BaseURL, &c.ModelID, &mv,
		&c.AuthMode, &c.CredentialRef, &c.TimeoutSeconds, &c.ContextLimit, &c.MaxOutputTokens,
		&c.Temperature, &ut, &ip, &en, &ap,
		&capsJ, &c.Status, &c.LastCheckedAt, &c.LastError, &c.KnownLimits, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return Connection{}, err
	}
	c.ModelVerified = mv != 0
	c.UseTemperature = ut != 0
	c.IsPaid = ip != 0
	c.Enabled = en != 0
	c.AllowPrivateNetwork = ap != 0
	c.HasCredential = c.AuthMode != "none" && c.CredentialRef != ""
	c.Capabilities = defaultCapabilities()
	_ = json.Unmarshal([]byte(capsJ), &c.Capabilities)
	return c, nil
}

// SaveProviderCatalog replaces the persisted SQLite model catalog for connID atomically.
func (s *Store) SaveProviderCatalog(ctx context.Context, connID string, catalog []ModelInfo) error {
	if strings.TrimSpace(connID) == "" {
		return nil
	}
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		if err := s.db.DB().QueryRowContext(ctx, `SELECT user_id FROM provider_connections WHERE id = ?`, connID).Scan(&userID); err != nil {
			return err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := s.db.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM provider_models WHERE connection_id = ?`, connID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO provider_models (
			connection_id, user_id, model_id, display_name, is_free, pricing_known,
			prompt_price, completion_price, context_length, available, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	seen := make(map[string]bool, len(catalog))
	for _, m := range catalog {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		var isFree sql.NullInt64
		if m.IsFree != nil {
			isFree.Valid = true
			if *m.IsFree {
				isFree.Int64 = 1
			}
		}
		pk := 0
		if m.PricingKnown {
			pk = 1
		}
		avail := 0
		if m.Available {
			avail = 1
		}
		if _, err := stmt.ExecContext(ctx, connID, userID, id, m.Name, isFree, pk, m.PromptPrice, m.CompletionPrice, m.ContextLength, avail, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListProviderCatalog returns persisted model catalog entries for connID (user-scoped).
func (s *Store) ListProviderCatalog(ctx context.Context, connID string) ([]ModelInfo, string, error) {
	if strings.TrimSpace(connID) == "" {
		return nil, "", nil
	}
	userID := domain.UserIDFromContext(ctx)
	var rows *sql.Rows
	var err error
	if userID != "" {
		rows, err = s.db.DB().QueryContext(ctx, `
			SELECT model_id, display_name, is_free, pricing_known, prompt_price, completion_price, context_length, available, updated_at
			FROM provider_models WHERE connection_id = ? AND user_id = ?
			ORDER BY rowid ASC`, connID, userID)
	} else {
		rows, err = s.db.DB().QueryContext(ctx, `
			SELECT model_id, display_name, is_free, pricing_known, prompt_price, completion_price, context_length, available, updated_at
			FROM provider_models WHERE connection_id = ?
			ORDER BY rowid ASC`, connID)
	}
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var out []ModelInfo
	var updatedAt string
	for rows.Next() {
		var m ModelInfo
		var isFree sql.NullInt64
		var pk, avail int
		var upd string
		if err := rows.Scan(&m.ID, &m.Name, &isFree, &pk, &m.PromptPrice, &m.CompletionPrice, &m.ContextLength, &avail, &upd); err != nil {
			return nil, "", err
		}
		if isFree.Valid {
			v := isFree.Int64 != 0
			m.IsFree = &v
		}
		m.PricingKnown = pk != 0
		m.Available = avail != 0
		if updatedAt == "" {
			updatedAt = upd
		}
		out = append(out, m)
	}
	return out, updatedAt, rows.Err()
}

// ContextLimitSource identifies where an effective context limit came from.
type ContextLimitSource string

const (
	ContextLimitSourceCatalog    ContextLimitSource = "catalog"
	ContextLimitSourceConnection ContextLimitSource = "connection"
	ContextLimitSourceDefault    ContextLimitSource = "default"
)

// ResolveContextLimit returns the effective context budget for the model
// selected on a connection: the provider catalog entry for that exact model
// wins whenever known, otherwise the connection limit, otherwise the legacy
// default. Unlike a hardcoded per-preset value this follows whichever model
// the user picked on whichever provider.
func (s *Store) ResolveContextLimit(ctx context.Context, conn Connection, modelID string) (int, ContextLimitSource) {
	if modelID != "" && conn.ID != "" {
		var ctxLen int
		userID := domain.UserIDFromContext(ctx)
		var err error
		if userID != "" {
			err = s.db.DB().QueryRowContext(ctx, `SELECT context_length FROM provider_models WHERE connection_id = ? AND user_id = ? AND model_id = ?`, conn.ID, userID, modelID).Scan(&ctxLen)
		} else {
			err = s.db.DB().QueryRowContext(ctx, `SELECT context_length FROM provider_models WHERE connection_id = ? AND model_id = ?`, conn.ID, modelID).Scan(&ctxLen)
		}
		if err == nil && ctxLen > 0 {
			return ctxLen, ContextLimitSourceCatalog
		}
	}
	if conn.ContextLimit > 0 {
		return conn.ContextLimit, ContextLimitSourceConnection
	}
	return 32768, ContextLimitSourceDefault
}

// EffectiveContextLimit returns the numeric effective context budget; see
// ResolveContextLimit for the resolution rules and source reporting.
func (s *Store) EffectiveContextLimit(ctx context.Context, conn Connection, modelID string) int {
	limit, _ := s.ResolveContextLimit(ctx, conn, modelID)
	return limit
}

// ListAllEnabledConnections returns enabled provider connections across users for background catalog sync.
func (s *Store) ListAllEnabledConnections(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.DB().QueryContext(ctx, `
		SELECT id, user_id, name, kind, provider_preset, protocol, base_url, model_id, model_verified,
		       auth_mode, credential_ref, timeout_seconds, context_limit, max_output_tokens,
		       temperature, use_temperature, is_paid, enabled, allow_private_network,
		       capabilities_json, status, last_checked_at, last_error, known_limits, created_at, updated_at
		FROM provider_connections WHERE enabled = 1 AND base_url != '' ORDER BY updated_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UserRules holds optional per-user system/style instructions (opt-in AGENTS.md profile).
type UserRules struct {
	UserID     string `json:"user_id"`
	Enabled    bool   `json:"enabled"`
	RulesText  string `json:"rules_text"`
	PresetName string `json:"preset_name"`
	UpdatedAt  string `json:"updated_at"`
}

// GetUserRules returns the user's optional rules profile (disabled and empty by default).
func (s *Store) GetUserRules(ctx context.Context) (UserRules, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return UserRules{}, nil
	}
	var out UserRules
	var en int
	err := s.db.DB().QueryRowContext(ctx, `
		SELECT user_id, enabled, rules_text, preset_name, updated_at
		FROM user_prompt_rules WHERE user_id = ?`, userID).
		Scan(&out.UserID, &en, &out.RulesText, &out.PresetName, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserRules{UserID: userID}, nil
	}
	if err != nil {
		return UserRules{}, err
	}
	out.Enabled = en != 0
	return out, nil
}

// SaveUserRules persists the current user's optional rules profile.
func (s *Store) SaveUserRules(ctx context.Context, enabled bool, rulesText, presetName string) error {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return errors.New("authenticated user context required")
	}
	en := 0
	if enabled {
		en = 1
	}
	text := strings.TrimSpace(rulesText)
	if len(text) > 16000 {
		text = text[:16000]
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO user_prompt_rules (user_id, enabled, rules_text, preset_name, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			enabled = excluded.enabled,
			rules_text = excluded.rules_text,
			preset_name = excluded.preset_name,
			updated_at = excluded.updated_at`,
		userID, en, text, strings.TrimSpace(presetName), now)
	return err
}
