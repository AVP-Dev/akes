package github

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrAccountNotFound = errors.New("GitHub account not connected")
	ErrAccountReauth   = errors.New("GitHub authorization expired; re-authorization required")
)

// Account is a connected GitHub account for one AKES user. Token material is never exposed.
type Account struct {
	ID               string `json:"id"`
	Login            string `json:"login"`
	AccountType      string `json:"account_type,omitempty"`
	AuthMethod       string `json:"auth_method"`
	ClientID         string `json:"client_id,omitempty"`
	Scopes           string `json:"scopes,omitempty"`
	TokenExpiresAt   string `json:"token_expires_at,omitempty"`
	GitHubAppSlug    string `json:"github_app_slug,omitempty"`
	InstallationID   int64  `json:"installation_id,omitempty"`
	Status           string `json:"status"`
	LastErrorMessage string `json:"last_error,omitempty"`
	LastCheckedAt    string `json:"last_checked_at,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

// sealed row-only fields (never serialized)
type accountSecrets struct {
	tokenNonce        string
	tokenCiphertext   string
	tokenEnv          string
	refreshNonce      string
	refreshCiphertext string
	refreshExpiresAt  string
}

// Store persists per-user GitHub account connections with vault-sealed OAuth tokens.
type Store struct {
	db     *storage.Store
	vault  *security.Vault
	client *OAuthClient

	refreshMu sync.Mutex
	// refreshInFlight serializes concurrent refresh attempts for the same account so two
	// simultaneous AccessToken calls cannot both consume (and burn) the same refresh token.
	refreshInFlight map[string]bool
	refreshCond     *sync.Cond
}

// NewStore constructs a GitHub account Store. vault may be nil only for env_ref accounts.
func NewStore(db *storage.Store, vault *security.Vault, oauth *OAuthClient) *Store {
	s := &Store{db: db, vault: vault, client: oauth, refreshInFlight: make(map[string]bool)}
	s.refreshCond = sync.NewCond(&s.refreshMu)
	return s
}

// SetOAuthClient swaps the OAuth endpoint client when settings change at runtime.
func (s *Store) SetOAuthClient(o *OAuthClient) {
	s.client = o
}

// OAuthClient returns the current OAuth endpoint client (nil when unconfigured).
func (s *Store) OAuthClient() *OAuthClient {
	if s == nil {
		return nil
	}
	return s.client
}

// SaveTokenInput captures the outcome of a completed OAuth grant or refresh.
type SaveTokenInput struct {
	Login            string
	AccountType      string
	AuthMethod       string
	ClientID         string
	AccessToken      string
	RefreshToken     string
	Scopes           string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	GitHubAppSlug    string
	InstallationID   int64
}

const accountColumns = `id, login, account_type, auth_method, client_id, scopes, token_expires_at,
	refresh_expires_at, github_app_slug, installation_id, status, last_error,
	last_checked_at, created_at, updated_at, token_nonce, token_ciphertext, token_env,
	refresh_nonce, refresh_ciphertext`

func scanAccount(row interface{ Scan(...any) error }) (Account, accountSecrets, error) {
	var a Account
	var sec accountSecrets
	err := row.Scan(&a.ID, &a.Login, &a.AccountType, &a.AuthMethod, &a.ClientID, &a.Scopes,
		&a.TokenExpiresAt, &sec.refreshExpiresAt, &a.GitHubAppSlug, &a.InstallationID,
		&a.Status, &a.LastErrorMessage, &a.LastCheckedAt, &a.CreatedAt, &a.UpdatedAt,
		&sec.tokenNonce, &sec.tokenCiphertext, &sec.tokenEnv,
		&sec.refreshNonce, &sec.refreshCiphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, accountSecrets{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, accountSecrets{}, err
	}
	return a, sec, nil
}

// SaveToken upserts the connected account for the current user, sealing both tokens in the Vault.
func (s *Store) SaveToken(ctx context.Context, in SaveTokenInput) (Account, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Account{}, errors.New("authenticated user context required")
	}
	if strings.TrimSpace(in.AccessToken) == "" {
		return Account{}, errors.New("access token is required")
	}
	if s.vault == nil {
		return Account{}, security.ErrVaultUnavailable
	}
	method := strings.TrimSpace(in.AuthMethod)
	if method == "" {
		method = "device"
	}
	if in.AccountType == "" {
		in.AccountType = "User"
	}

	// Reuse the existing account row (by login) so tokens rotate in place.
	id := domain.NewID("gha")
	existing, existingSec, err := s.getByLoginRaw(ctx, in.Login)
	if err == nil {
		id = existing.ID
		if in.ClientID == "" {
			in.ClientID = existing.ClientID
		}
		if in.GitHubAppSlug == "" {
			in.GitHubAppSlug = existing.GitHubAppSlug
		}
		if in.InstallationID == 0 {
			in.InstallationID = existing.InstallationID
		}
		if existing.AuthMethod != "env_ref" {
			method = existing.AuthMethod
		}
	}

	nonce, ct, err := s.vault.Seal(in.AccessToken, userID+":"+id)
	if err != nil {
		return Account{}, err
	}
	// When the grant omitted a refresh token (some GitHub refresh responses do), keep the
	// previously stored one: unseal and re-seal it into the new record. An empty ciphertext
	// is indistinguishable from "no refresh token", so blank overwrite would lose it.
	refreshToken := strings.TrimSpace(in.RefreshToken)
	if refreshToken == "" && existing.ID != "" && existing.AuthMethod != "env_ref" {
		if s.vault != nil {
			if prev, pErr := s.vault.Open(existingSec.refreshNonce, existingSec.refreshCiphertext, userID+":"+existing.ID+":refresh"); pErr == nil {
				refreshToken = prev
			}
		}
	}
	if in.RefreshExpiresAt.IsZero() && refreshToken != "" {
		// Preserved refresh material keeps its previous expiry if the caller did not supply one.
		if existing.ID != "" {
			if exp, pErr := time.Parse(time.RFC3339Nano, existingSec.refreshExpiresAt); pErr == nil {
				in.RefreshExpiresAt = exp
			}
		}
	}
	rNonce, rCt := "", ""
	if refreshToken != "" {
		rNonce, rCt, err = s.vault.Seal(refreshToken, userID+":"+id+":refresh")
		if err != nil {
			return Account{}, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	expFmt := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}

	_, err = s.db.DB().ExecContext(ctx, `
		INSERT INTO github_accounts(id, user_id, login, account_type, auth_method, client_id,
			token_nonce, token_ciphertext, token_env, refresh_nonce, refresh_ciphertext, scopes,
			token_expires_at, refresh_expires_at, github_app_slug, installation_id, status,
			created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, 'active', ?, ?)
		ON CONFLICT(user_id, login) DO UPDATE SET
			account_type = excluded.account_type,
			auth_method = excluded.auth_method,
			client_id = excluded.client_id,
			token_nonce = excluded.token_nonce,
			token_ciphertext = excluded.token_ciphertext,
			refresh_nonce = excluded.refresh_nonce,
			refresh_ciphertext = excluded.refresh_ciphertext,
			scopes = excluded.scopes,
			token_expires_at = excluded.token_expires_at,
			refresh_expires_at = excluded.refresh_expires_at,
			github_app_slug = excluded.github_app_slug,
			installation_id = excluded.installation_id,
			status = 'active',
			last_error = '',
			updated_at = excluded.updated_at`,
		id, userID, in.Login, in.AccountType, method, strings.TrimSpace(in.ClientID),
		nonce, ct, rNonce, rCt, strings.TrimSpace(in.Scopes),
		expFmt(in.AccessExpiresAt), expFmt(in.RefreshExpiresAt), in.GitHubAppSlug, in.InstallationID,
		now, now,
	)
	if err != nil {
		return Account{}, err
	}
	if s.client != nil && s.client.redactor != nil {
		s.client.redactor.AddSecrets(in.AccessToken)
		if strings.TrimSpace(in.RefreshToken) != "" {
			s.client.redactor.AddSecrets(strings.TrimSpace(in.RefreshToken))
		}
	}
	s.db.RecordAudit(ctx, "github", "account_connected", userID, "github_account", in.Login, "ok", map[string]any{"method": method})
	return s.GetByLogin(ctx, in.Login)
}

// SaveEnvAccount registers an environment-variable-backed account (no OAuth).
func (s *Store) SaveEnvAccount(ctx context.Context, login, envName string) (Account, error) {
	userID := domain.UserIDFromContext(ctx)
	if userID == "" {
		return Account{}, errors.New("authenticated user context required")
	}
	envName = strings.TrimSpace(envName)
	if envName == "" {
		return Account{}, errors.New("token_env is required")
	}
	id := domain.NewID("gha")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.DB().ExecContext(ctx, `
		INSERT INTO github_accounts(id, user_id, login, account_type, auth_method, client_id,
			token_nonce, token_ciphertext, token_env, refresh_nonce, refresh_ciphertext, scopes,
			token_expires_at, refresh_expires_at, github_app_slug, installation_id, status,
			created_at, updated_at)
		VALUES (?, ?, ?, 'User', 'env_ref', '', '', '', ?, '', '', '', '', '', '', 0, 'active', ?, ?)
		ON CONFLICT(user_id, login) DO UPDATE SET
			token_env = excluded.token_env,
			status = 'active',
			last_error = '',
			updated_at = excluded.updated_at`,
		id, userID, login, envName, now, now,
	)
	if err != nil {
		return Account{}, err
	}
	return s.GetByLogin(ctx, login)
}

// List returns all connected GitHub accounts for the current user (newest first).
func (s *Store) List(ctx context.Context) ([]Account, error) {
	userID := domain.UserIDFromContext(ctx)
	rows, err := s.db.DB().QueryContext(ctx, `
		SELECT `+accountColumns+`
		FROM github_accounts WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, _, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Get fetches one account owned by the current user.
func (s *Store) Get(ctx context.Context, id string) (Account, error) {
	a, _, err := s.getRaw(ctx, "id = ?", id)
	return a, err
}

// GetByLogin fetches one account by GitHub login owned by the current user.
func (s *Store) GetByLogin(ctx context.Context, login string) (Account, error) {
	a, _, err := s.getByLoginRaw(ctx, login)
	return a, err
}

func (s *Store) getRaw(ctx context.Context, where string, args ...any) (Account, accountSecrets, error) {
	userID := domain.UserIDFromContext(ctx)
	row := s.db.DB().QueryRowContext(ctx, `SELECT `+accountColumns+`
		FROM github_accounts WHERE user_id = ? AND `+where, append([]any{userID}, args...)...)
	return scanAccount(row)
}

func (s *Store) getByLoginRaw(ctx context.Context, login string) (Account, accountSecrets, error) {
	return s.getRaw(ctx, "login = ?", login)
}

// beginRefresh marks an account refresh in flight. While one runs, other callers wait and
// take over the (already consumed) refresh state: they must re-read the rotated token from
// storage instead of calling the token endpoint again.
func (s *Store) beginRefresh(accountID string) (iAmFirst bool) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.refreshInFlight[accountID] {
		// A refresh is (or was just) running: wait for it to finish, then report
		// that this caller must re-read instead of refreshing.
		for s.refreshInFlight[accountID] {
			s.refreshCond.Wait()
		}
		return false
	}
	s.refreshInFlight[accountID] = true
	return true
}

// endRefresh clears the in-flight marker and wakes all waiters.
func (s *Store) endRefresh(accountID string) {
	s.refreshMu.Lock()
	delete(s.refreshInFlight, accountID)
	s.refreshCond.Broadcast()
	s.refreshMu.Unlock()
}

// AccessToken decrypts and returns the account's current access token.
// Expired user tokens with a live refresh token trigger automatic refresh and persistence.
func (s *Store) AccessToken(ctx context.Context, accountID string) (string, error) {
	a, sec, err := s.getRaw(ctx, "id = ?", accountID)
	if err != nil {
		return "", err
	}
	if a.Status == "revoked" {
		return "", ErrAccountNotFound
	}
	if a.AuthMethod == "env_ref" {
		if sec.tokenEnv == "" {
			return "", ErrAccountNotFound
		}
		return strings.TrimSpace(os.Getenv(sec.tokenEnv)), nil
	}
	if s.vault == nil {
		return "", security.ErrVaultUnavailable
	}
	userID := domain.UserIDFromContext(ctx)
	tok, err := s.vault.Open(sec.tokenNonce, sec.tokenCiphertext, userID+":"+a.ID)
	if err != nil {
		return "", err
	}
	// Auto-refresh expiring tokens when a refresh token is available. Concurrent callers
	// wait for the in-flight refresh, then re-read the rotated token from storage
	// instead of burning the same refresh token twice.
	if a.TokenExpiresAt != "" {
		if exp, pErr := time.Parse(time.RFC3339Nano, a.TokenExpiresAt); pErr == nil && time.Now().After(exp.Add(-2*time.Minute)) {
			if !s.beginRefresh(a.ID) {
				// Another caller refreshed: unseal the fresh token.
				fresh, freshSec, fErr := s.getRaw(ctx, "id = ?", accountID)
				if fErr != nil {
					return "", fErr
				}
				if fresh.Status == "reauth_required" {
					return "", ErrAccountReauth
				}
				return s.vault.Open(freshSec.tokenNonce, freshSec.tokenCiphertext, userID+":"+a.ID)
			}
			defer s.endRefresh(a.ID)

			// A caller may have read the old token before another goroutine completed
			// its refresh, but only acquire the refresh lock after that refresh ended.
			// Re-read under the lock so this late caller reuses the rotated token
			// instead of consuming the same refresh token a second time.
			latest, latestSec, latestErr := s.getRaw(ctx, "id = ?", accountID)
			if latestErr != nil {
				return "", latestErr
			}
			if latest.Status == "revoked" {
				return "", ErrAccountNotFound
			}
			if latest.Status == "reauth_required" {
				return "", ErrAccountReauth
			}
			latestToken, openErr := s.vault.Open(latestSec.tokenNonce, latestSec.tokenCiphertext, userID+":"+latest.ID)
			if openErr != nil {
				return "", openErr
			}
			if latest.TokenExpiresAt != "" {
				if latestExpiry, parseErr := time.Parse(time.RFC3339Nano, latest.TokenExpiresAt); parseErr == nil && !time.Now().After(latestExpiry.Add(-2*time.Minute)) {
					return latestToken, nil
				}
			}

			refreshed, rErr := s.refreshAccount(ctx, latest, latestSec)
			if rErr != nil {
				_ = s.MarkStatus(ctx, latest.ID, "reauth_required", rErr.Error())
				return "", ErrAccountReauth
			}
			return refreshed, nil
		}
	}
	return tok, nil
}

// RefreshToken decrypts and returns the account's refresh token (empty when absent).
func (s *Store) RefreshToken(ctx context.Context, accountID string) (string, error) {
	_, sec, err := s.getRaw(ctx, "id = ?", accountID)
	if err != nil {
		return "", err
	}
	if sec.refreshNonce == "" || s.vault == nil {
		return "", nil
	}
	userID := domain.UserIDFromContext(ctx)
	return s.vault.Open(sec.refreshNonce, sec.refreshCiphertext, userID+":"+accountID+":refresh")
}

// refreshAccount performs a refresh-token exchange and persists rotated tokens.
func (s *Store) refreshAccount(ctx context.Context, a Account, _ accountSecrets) (string, error) {
	if s.client == nil {
		return "", errors.New("OAuth client not configured")
	}
	rt, err := s.RefreshToken(ctx, a.ID)
	if err != nil || rt == "" {
		return "", ErrAccountReauth
	}
	tr, err := s.client.RefreshAccessToken(ctx, rt)
	if err != nil {
		return "", err
	}
	accessExp, refreshExp := TokenExpiry(tr, time.Now())
	newRefresh := tr.RefreshToken
	if newRefresh == "" {
		newRefresh = rt
	}
	if _, err := s.SaveToken(ctx, SaveTokenInput{
		Login:            a.Login,
		AccountType:      a.AccountType,
		AuthMethod:       a.AuthMethod,
		AccessToken:      tr.AccessToken,
		RefreshToken:     newRefresh,
		Scopes:           tr.Scope,
		AccessExpiresAt:  accessExp,
		RefreshExpiresAt: refreshExp,
	}); err != nil {
		return "", err
	}
	return tr.AccessToken, nil
}

// MarkStatus records reauth/revocation diagnostics for an account.
func (s *Store) MarkStatus(ctx context.Context, accountID, status, lastErr string) error {
	userID := domain.UserIDFromContext(ctx)
	_, err := s.db.DB().ExecContext(ctx, `
		UPDATE github_accounts SET status = ?, last_error = ?, updated_at = ?
		WHERE id = ? AND user_id = ?`,
		status, strings.TrimSpace(lastErr), time.Now().UTC().Format(time.RFC3339Nano), accountID, userID)
	return err
}

// Disconnect removes the account row, deleting all vault-sealed token material.
func (s *Store) Disconnect(ctx context.Context, accountID string) error {
	userID := domain.UserIDFromContext(ctx)
	a, err := s.Get(ctx, accountID)
	if err != nil {
		return err
	}
	res, err := s.db.DB().ExecContext(ctx, `DELETE FROM github_accounts WHERE id = ? AND user_id = ?`, accountID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrAccountNotFound
	}
	s.db.RecordAudit(ctx, "github", "account_disconnected", userID, "github_account", a.Login, "ok", nil)
	return nil
}
