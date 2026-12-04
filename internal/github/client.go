package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrTokenMissing = errors.New("GitHub token is not configured")
	ownerRepoRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// APIHostFromBaseURL extracts the HTTPS host from an API base URL ("" when unset/invalid).
// Used to derive the trusted GHES host for git token authentication.
func APIHostFromBaseURL(baseURL string) string {
	u := strings.TrimSpace(baseURL)
	if !strings.HasPrefix(strings.ToLower(u), "https://") {
		return ""
	}
	rest := u[len("https://"):]
	if i := strings.IndexAny(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	if strings.Contains(rest, "@") {
		return ""
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		rest = rest[:i]
	}
	rest = strings.ToLower(strings.TrimSpace(rest))
	if rest == "" || strings.ContainsAny(rest, " \t\\") {
		return ""
	}
	return rest
}

// ValidateOwnerRepo checks and normalizes "owner/repo" identifiers.
func ValidateOwnerRepo(ownerRepo string) (string, error) {
	cleaned := strings.Trim(strings.TrimSpace(ownerRepo), "/")
	if !ownerRepoRe.MatchString(cleaned) || strings.Contains(cleaned, "..") {
		return "", fmt.Errorf("invalid owner/repo format: %q", ownerRepo)
	}
	return cleaned, nil
}

// Repository models key fields of a GitHub repository (using stable numeric ID).
type Repository struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Description   string `json:"description"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
}

// Branch represents a GitHub branch summary.
type Branch struct {
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
}

// PullRequest represents a GitHub pull request summary.
type PullRequest struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body,omitempty"`
	Head    struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// Client interacts with GitHub REST API v3.
type Client struct {
	baseURL  string
	token    string
	http     *http.Client
	redactor *security.Redactor
}

// NewClient constructs a GitHub client from config.GitHubConfig.
func NewClient(cfg config.GitHubConfig, redactor *security.Redactor) *Client {
	base := strings.TrimRight(cfg.APIBaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	tok := config.ResolveSecret(cfg.Token, cfg.TokenEnv)
	if redactor != nil && tok != "" {
		redactor.AddSecrets(tok)
	}
	allowLoopback := strings.HasPrefix(base, "http://127.0.0.1") || strings.HasPrefix(base, "http://localhost")
	return &Client{
		baseURL: base,
		token:   tok,
		http: security.NewSafeHTTPClient(security.OutboundPolicy{
			AllowPrivateNetwork: allowLoopback,
			AllowPlainHTTP:      allowLoopback,
			Timeout:             30 * time.Second,
		}),
		redactor: redactor,
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any, requireAuth bool) error {
	_, err := c.doWithHeaders(ctx, method, path, body, out, requireAuth)
	return err
}

func (c *Client) doWithHeaders(ctx context.Context, method, path string, body any, out any, requireAuth bool) (http.Header, error) {
	if requireAuth && strings.TrimSpace(c.token) == "" {
		return nil, ErrTokenMissing
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}

	maxAttempts := 1
	if method == http.MethodGet {
		maxAttempts = 3
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "AKES/"+buildinfo.Version)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if c.redactor != nil {
				lastErr = errors.New(c.redactor.Redact(err.Error()))
			} else {
				lastErr = err
			}
			if attempt < maxAttempts-1 && ctx.Err() == nil {
				if sErr := sleepGitHubBackoff(ctx, attempt, 0); sErr != nil {
					return nil, sErr
				}
				continue
			}
			return nil, lastErr
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out != nil && len(raw) > 0 {
				if err := json.Unmarshal(raw, out); err != nil {
					return resp.Header, err
				}
			}
			return resp.Header, nil
		}
		msg := strings.TrimSpace(string(raw))
		if c.redactor != nil {
			msg = c.redactor.Redact(msg)
		}
		lastErr = fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, msg)
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if retryable && attempt < maxAttempts-1 {
			ra := parseGitHubRetryAfter(resp.Header.Get("Retry-After"))
			if sErr := sleepGitHubBackoff(ctx, attempt, ra); sErr != nil {
				return nil, sErr
			}
			continue
		}
		return nil, lastErr
	}
	return nil, lastErr
}

func parseGitHubRetryAfter(h string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && secs > 0 {
		if secs > 15 {
			secs = 15
		}
		return time.Duration(secs) * time.Second
	}
	return 0
}

func sleepGitHubBackoff(ctx context.Context, attempt int, d time.Duration) error {
	if d <= 0 {
		d = time.Duration(200*(1<<attempt)) * time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func hasNextPage(linkHeader string) bool {
	return strings.Contains(linkHeader, `rel="next"`)
}

func (c *Client) ListRepositories(ctx context.Context, page, perPage int) ([]Repository, error) {
	return c.ListRepositoriesFiltered(ctx, page, perPage, "all")
}

// ListRepositoriesFiltered lists the authenticated user's repositories with visibility filter.
func (c *Client) ListRepositoriesFiltered(ctx context.Context, page, perPage int, visibility string) ([]Repository, error) {
	if page <= 0 {
		page = 1
	}
	if perPage <= 0 || perPage > 100 {
		perPage = 30
	}
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis != "public" && vis != "private" {
		vis = "all"
	}
	var repos []Repository
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/user/repos?sort=updated&visibility=%s&page=%d&per_page=%d", vis, page, perPage), nil, &repos, true)
	return repos, err
}

func (c *Client) SearchRepositories(ctx context.Context, query string, limit int) ([]Repository, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var res struct {
		Items []Repository `json:"items"`
	}
	path := fmt.Sprintf("/search/repositories?q=%s&per_page=%d", url.QueryEscape(query), limit)
	err := c.do(ctx, http.MethodGet, path, nil, &res, false)
	return res.Items, err
}

func (c *Client) RepositoryInfo(ctx context.Context, ownerRepo string) (Repository, error) {
	var repo Repository
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return repo, err
	}
	err = c.do(ctx, http.MethodGet, "/repos/"+clean, nil, &repo, false)
	return repo, err
}

func (c *Client) ListBranches(ctx context.Context, ownerRepo string) ([]Branch, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return nil, err
	}
	var all []Branch
	for page := 1; page <= 5; page++ {
		var batch []Branch
		hdr, err := c.doWithHeaders(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/branches?per_page=100&page=%d", clean, page), nil, &batch, false)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if !hasNextPage(hdr.Get("Link")) || len(batch) < 100 {
			break
		}
	}
	return all, nil
}

func (c *Client) ListPullRequests(ctx context.Context, ownerRepo, state string) ([]PullRequest, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return nil, err
	}
	if state == "" {
		state = "open"
	}
	var all []PullRequest
	for page := 1; page <= 5; page++ {
		var batch []PullRequest
		hdr, err := c.doWithHeaders(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls?state=%s&per_page=50&page=%d", clean, url.QueryEscape(state), page), nil, &batch, false)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if !hasNextPage(hdr.Get("Link")) || len(batch) < 50 {
			break
		}
	}
	return all, nil
}

func (c *Client) PullRequestInfo(ctx context.Context, ownerRepo string, number int) (PullRequest, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return PullRequest{}, err
	}
	var pr PullRequest
	err = c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", clean, number), nil, &pr, false)
	return pr, err
}

// CreatePullRequest opens a PR (PUBLISH access level; caller must enforce approval).
func (c *Client) CreatePullRequest(ctx context.Context, ownerRepo, title, head, base, body string) (PullRequest, error) {
	clean, err := ValidateOwnerRepo(ownerRepo)
	if err != nil {
		return PullRequest{}, err
	}
	var pr PullRequest
	err = c.do(ctx, http.MethodPost, "/repos/"+clean+"/pulls", map[string]any{
		"title": title,
		"head":  head,
		"base":  base,
		"body":  body,
	}, &pr, true)
	return pr, err
}

// CreateRepository creates a GitHub repository (PUBLISH access level; caller must enforce approval).
func (c *Client) CreateRepository(ctx context.Context, name, description string, private bool) (Repository, error) {
	var repo Repository
	err := c.do(ctx, http.MethodPost, "/user/repos", map[string]any{
		"name":        name,
		"description": description,
		"private":     private,
	}, &repo, true)
	return repo, err
}
