package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

// ErrNoConnectedAccount is returned when a user has no usable GitHub account connected.
var ErrNoConnectedAccount = errors.New("no GitHub account connected")

// AuthStore resolves per-user tokens for AccountClient.
type AuthStore interface {
	AccessToken(ctx context.Context, accountID string) (string, error)
	List(ctx context.Context) ([]Account, error)
}

// NewAccountClient builds an API client authorized as the given connected account.
// The token stays server-side: it is never returned to callers, logged, or embedded in URLs.
// ctx must carry the authenticated user (token resolution is user-scoped).
func NewAccountClient(ctx context.Context, cfg config.GitHubConfig, redactor *security.Redactor, store AuthStore, accountID string) (*Client, error) {
	if store == nil {
		return nil, ErrNoConnectedAccount
	}
	tok, err := store.AccessToken(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if tok == "" {
		return nil, ErrAccountReauth
	}
	return NewClientWithToken(cfg, redactor, tok), nil
}

// NewDefaultAccountClient picks a deterministic default account: the first (newest
// connected, per Store.List ordering) usable account, skipping accounts already marked
// revoked. Prefer the returned Account to surface which identity is in use; callers that
// need a specific account must use NewAccountClient with an explicit ID.
func NewDefaultAccountClient(ctx context.Context, cfg config.GitHubConfig, redactor *security.Redactor, store AuthStore) (*Client, Account, error) {
	if store == nil {
		return nil, Account{}, ErrNoConnectedAccount
	}
	accounts, err := store.List(ctx)
	if err != nil {
		return nil, Account{}, err
	}
	var reauth Account
	for _, a := range accounts {
		if a.Status == "active" {
			c, cErr := NewAccountClient(ctx, cfg, redactor, store, a.ID)
			if cErr != nil {
				return nil, a, cErr
			}
			return c, a, nil
		}
		if a.Status == "reauth_required" && reauth.ID == "" {
			reauth = a
		}
	}
	if reauth.ID != "" {
		return nil, reauth, ErrAccountReauth
	}
	return nil, Account{}, ErrNoConnectedAccount
}

// NewClientWithToken constructs a client with an explicit bearer token (server-side use only).
func NewClientWithToken(cfg config.GitHubConfig, redactor *security.Redactor, token string) *Client {
	base := strings.TrimRight(cfg.APIBaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	if redactor != nil && token != "" {
		redactor.AddSecrets(token)
	}
	allowLoopback := strings.HasPrefix(base, "http://127.0.0.1") || strings.HasPrefix(base, "http://localhost")
	return &Client{
		baseURL:  base,
		token:    token,
		http:     security.NewSafeHTTPClient(security.OutboundPolicy{AllowPrivateNetwork: allowLoopback, AllowPlainHTTP: allowLoopback, Timeout: 30 * time.Second}),
		redactor: redactor,
	}
}

// RateLimitSnapshot summarizes remaining API budget from response headers.
type RateLimitSnapshot struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"reset_at"`
}

// FetchRateLimit performs a lightweight /rate_limit request.
func (c *Client) FetchRateLimit(ctx context.Context) (RateLimitSnapshot, error) {
	hdr, err := c.doWithHeaders(ctx, http.MethodGet, "/rate_limit", nil, nil, true)
	if err != nil {
		return RateLimitSnapshot{}, err
	}
	return parseRateLimitHeaders(hdr), nil
}

func parseRateLimitHeaders(h http.Header) RateLimitSnapshot {
	atoi := func(s string) int {
		n := 0
		for _, ch := range strings.TrimSpace(s) {
			if ch < '0' || ch > '9' {
				return 0
			}
			n = n*10 + int(ch-'0')
		}
		return n
	}
	reset := time.Time{}
	if v := h.Get("X-RateLimit-Reset"); v != "" {
		if n := atoi(v); n > 0 {
			reset = time.Unix(int64(n), 0).UTC()
		}
	}
	return RateLimitSnapshot{
		Limit:     atoi(h.Get("X-RateLimit-Limit")),
		Remaining: atoi(h.Get("X-RateLimit-Remaining")),
		ResetAt:   reset,
	}
}

// OwnerLogin returns the authenticated user's login (GET /user).
func (c *Client) OwnerLogin(ctx context.Context) (string, string, error) {
	var u struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	if err := c.do(ctx, http.MethodGet, "/user", nil, &u, true); err != nil {
		return "", "", err
	}
	return u.Login, u.Type, nil
}

// ForkRepo creates a fork of ownerRepo for the authenticated account.
func (c *Client) ForkRepo(ctx context.Context, ownerRepo string) (Repository, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return Repository{}, err
	}
	var repo Repository
	err = c.do(ctx, http.MethodPost, "/repos/"+clean+"/forks", map[string]any{}, &repo, true)
	return repo, err
}

// ForkStatus waits briefly for the fork clone to become available (GitHub forks are async).
func (c *Client) ForkStatus(ctx context.Context, ownerRepo string, attempts int) (Repository, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return Repository{}, err
	}
	if attempts <= 0 || attempts > 10 {
		attempts = 5
	}
	var lastErr error
	for range attempts {
		repo, err := c.RepositoryInfo(ctx, clean)
		if err == nil && repo.ID != 0 {
			return repo, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return Repository{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return Repository{}, fmt.Errorf("fork not ready: %w", lastErr)
}
