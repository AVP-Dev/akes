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
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
)

var ErrTokenMissing = errors.New("GitHub token is not configured")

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
	return &Client{
		baseURL:  base,
		token:    tok,
		http:     &http.Client{Timeout: 30 * time.Second},
		redactor: redactor,
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any, requireAuth bool) error {
	if requireAuth && strings.TrimSpace(c.token) == "" {
		return ErrTokenMissing
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "AKES/0.1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if c.redactor != nil {
			return errors.New(c.redactor.Redact(err.Error()))
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if c.redactor != nil {
			msg = c.redactor.Redact(msg)
		}
		return fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *Client) ListRepositories(ctx context.Context, page, perPage int) ([]Repository, error) {
	if page <= 0 {
		page = 1
	}
	if perPage <= 0 || perPage > 100 {
		perPage = 30
	}
	var repos []Repository
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/user/repos?sort=updated&page=%d&per_page=%d", page, perPage), nil, &repos, true)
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
	ownerRepo = strings.Trim(ownerRepo, "/")
	err := c.do(ctx, http.MethodGet, "/repos/"+ownerRepo, nil, &repo, false)
	return repo, err
}

func (c *Client) ListBranches(ctx context.Context, ownerRepo string) ([]Branch, error) {
	var branches []Branch
	err := c.do(ctx, http.MethodGet, "/repos/"+strings.Trim(ownerRepo, "/")+"/branches?per_page=100", nil, &branches, false)
	return branches, err
}

func (c *Client) ListPullRequests(ctx context.Context, ownerRepo, state string) ([]PullRequest, error) {
	if state == "" {
		state = "open"
	}
	var prs []PullRequest
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls?state=%s&per_page=50", strings.Trim(ownerRepo, "/"), url.QueryEscape(state)), nil, &prs, false)
	return prs, err
}

func (c *Client) PullRequestInfo(ctx context.Context, ownerRepo string, number int) (PullRequest, error) {
	var pr PullRequest
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", strings.Trim(ownerRepo, "/"), number), nil, &pr, false)
	return pr, err
}

// CreatePullRequest opens a PR (PUBLISH access level; caller must enforce approval).
func (c *Client) CreatePullRequest(ctx context.Context, ownerRepo, title, head, base, body string) (PullRequest, error) {
	var pr PullRequest
	err := c.do(ctx, http.MethodPost, "/repos/"+strings.Trim(ownerRepo, "/")+"/pulls", map[string]any{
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
