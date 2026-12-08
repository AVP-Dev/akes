package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"context"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/projects"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tasks"
)

// registerGitHubRoutes mounts all native GitHub integration endpoints.
func (a *Application) registerGitHubRoutes(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc) {
	// Account connection lifecycle
	mux.HandleFunc("GET /api/github/status", authWrap(a.handleGitHubStatus))
	mux.HandleFunc("POST /api/github/device/start", authWrap(a.handleGitHubDeviceStart))
	mux.HandleFunc("POST /api/github/device/poll", authWrap(a.handleGitHubDevicePoll))
	mux.HandleFunc("GET /api/github/web/start", authWrap(a.handleGitHubWebStart))
	mux.HandleFunc("GET /api/github/web/callback", authWrap(a.handleGitHubWebCallback))
	mux.HandleFunc("POST /api/github/accounts/{id}/disconnect", authWrap(a.handleGitHubDisconnect))
	mux.HandleFunc("POST /api/github/accounts/{id}/reauth", authWrap(a.handleGitHubReauth))
	mux.HandleFunc("POST /api/github/accounts/env", authWrap(a.handleGitHubEnvAccount))
	mux.HandleFunc("GET /api/github/rate-limit", authWrap(a.handleGitHubRateLimit))

	// Repository browser
	mux.HandleFunc("GET /api/github/repositories", authWrap(a.handleGitHubRepositories))
	mux.HandleFunc("GET /api/github/search", authWrap(a.handleGitHubSearch))
	mux.HandleFunc("GET /api/github/repositories/{ownerRepo}/info", authWrap(a.handleGitHubRepoInfo))

	// Project operations
	mux.HandleFunc("POST /api/projects/clone", authWrap(a.handleProjectClone))
	mux.HandleFunc("POST /api/projects/{id}/copy", authWrap(a.handleProjectCopy))
	mux.HandleFunc("POST /api/projects/{id}/fork", authWrap(a.handleProjectFork))
	mux.HandleFunc("POST /api/projects/{id}/pull", authWrap(a.handleProjectPull))
	mux.HandleFunc("POST /api/projects/{id}/push", authWrap(a.handleProjectPush))
	mux.HandleFunc("GET /api/projects/{id}/status", authWrap(a.handleProjectStatus))
	mux.HandleFunc("GET /api/projects/{id}/branches", authWrap(a.handleProjectBranches))
	mux.HandleFunc("POST /api/projects/{id}/branches", authWrap(a.handleProjectBranchAction))
	mux.HandleFunc("GET /api/projects/{id}/worktrees", authWrap(a.handleProjectWorktrees))
	mux.HandleFunc("POST /api/projects/{id}/worktrees", authWrap(a.handleProjectWorktreeAction))
	mux.HandleFunc("POST /api/projects/{id}/launch", authWrap(a.handleProjectLaunchAgent))
}

// ghAccountStore lazily constructs the GitHub account store.
func (a *Application) ghAccountStore() *github.Store {
	a.ghStoreOnce.Do(func() {
		a.ghAccounts = github.NewStore(a.Store, a.Vault, nil)
	})
	return a.ghAccounts
}

// tokenProvider resolves the current user's GitHub token for git operations.
func (a *Application) tokenProvider() projects.TokenProvider {
	return func(ctx context.Context) string {
		return a.githubTokenForUser(ctx)
	}
}

func (a *Application) githubTokenForUser(ctx context.Context) string {
	store := a.ghAccountStore()
	if store == nil {
		return ""
	}
	accounts, err := store.List(ctx)
	if err != nil || len(accounts) == 0 {
		return ""
	}
	for _, acct := range accounts {
		if acct.Status != "active" && acct.Status != "reauth_required" {
			continue
		}
		tok, err := store.AccessToken(ctx, acct.ID)
		if err == nil && tok != "" {
			return tok
		}
	}
	return ""
}

func (a *Application) ghAPIClient(ctx context.Context) (*github.Client, error) {
	cfg := a.currentConfig().GitHub
	store := a.ghAccountStore()
	client, _, err := github.NewDefaultAccountClient(ctx, cfg, a.Redactor, store)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// --- Account lifecycle handlers ---

type ghStatusView struct {
	Connected         bool                      `json:"connected"`
	Accounts          []github.Account          `json:"accounts"`
	AppConfigured     bool                      `json:"app_configured"`
	ClientIDSet       bool                      `json:"client_id_set"`
	WebFlowAvailable  bool                      `json:"web_flow_available"`
	DeviceFlowEnabled bool                      `json:"device_flow_enabled"`
	RateLimit         *github.RateLimitSnapshot `json:"rate_limit,omitempty"`
}

func (a *Application) handleGitHubStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := a.ghAccountStore()
	accounts, err := store.List(ctx)
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	cfg := a.currentConfig()
	view := ghStatusView{
		Connected:         len(accounts) > 0,
		Accounts:          accounts,
		ClientIDSet:       strings.TrimSpace(cfg.GitHub.ClientID) != "" || strings.TrimSpace(cfg.GitHub.DeviceClientID) != "",
		WebFlowAvailable:  strings.TrimSpace(cfg.GitHub.ClientID) != "" && strings.TrimSpace(config.ResolveSecret(cfg.GitHub.ClientSecret, cfg.GitHub.ClientSecretEnv)) != "",
		DeviceFlowEnabled: true,
	}
	if v, err := a.ghAPIClient(ctx); err == nil {
		if snap, rlErr := v.FetchRateLimit(ctx); rlErr == nil {
			view.RateLimit = &snap
		}
	}
	ghWriteJSON(w, http.StatusOK, view)
}

func (a *Application) handleGitHubDeviceStart(w http.ResponseWriter, r *http.Request) {
	cfg := a.currentConfig().GitHub
	if strings.TrimSpace(cfg.ClientID) == "" && strings.TrimSpace(cfg.DeviceClientID) == "" {
		http.Error(w, "GitHub OAuth Client ID is not configured. Register a GitHub App and set github.client_id (or github.device_client_id).", http.StatusBadRequest)
		return
	}
	oauth := a.githubOAuth()
	if oauth == nil {
		writeGitHubError(w, errors.New("GitHub OAuth client is not configured"))
		return
	}
	dc, err := oauth.StartDeviceFlow(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, dc)
}

func (a *Application) handleGitHubDevicePoll(w http.ResponseWriter, r *http.Request) {
	oauth := a.githubOAuth()
	if oauth == nil {
		writeGitHubError(w, errors.New("GitHub OAuth client is not configured"))
		return
	}
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.DeviceCode) == "" {
		http.Error(w, "device_code required", http.StatusBadRequest)
		return
	}
	tr, err := oauth.PollDeviceFlow(r.Context(), req.DeviceCode)
	if err != nil {
		if errors.Is(err, github.ErrDeviceFlowPending) || errors.Is(err, github.ErrDeviceFlowSlowDown) {
			ghWriteJSON(w, http.StatusOK, map[string]any{"status": "pending", "reason": err.Error()})
			return
		}
		writeGitHubError(w, err)
		return
	}
	a.finishGitHubLogin(w, r, tr, "device")
}

// finishGitHubLogin resolves the login for freshly obtained tokens and stores the account.
func (a *Application) finishGitHubLogin(w http.ResponseWriter, r *http.Request, tr github.TokenResponse, method string) {
	cfg := a.currentConfig().GitHub
	client := github.NewClientWithToken(cfg, a.Redactor, tr.AccessToken)
	login, accountType, err := client.OwnerLogin(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	accessExp, refreshExp := github.TokenExpiry(tr, time.Now())
	acct, err := a.ghAccountStore().SaveToken(r.Context(), github.SaveTokenInput{
		Login:            login,
		AccountType:      accountType,
		AuthMethod:       method,
		AccessToken:      tr.AccessToken,
		RefreshToken:     tr.RefreshToken,
		Scopes:           tr.Scope,
		AccessExpiresAt:  accessExp,
		RefreshExpiresAt: refreshExp,
	})
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, acct)
}

func (a *Application) handleGitHubWebStart(w http.ResponseWriter, r *http.Request) {
	oauth := a.githubOAuth()
	if oauth == nil || !oauth.WebFlowEnabled() {
		http.Error(w, "OAuth web flow requires client_id and client_secret configuration", http.StatusBadRequest)
		return
	}
	state, err := RandomTokenHex(16)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Bind state to this session (CSRF protection for the OAuth roundtrip).
	if !a.OAuthStateSave(SessionFromContext(r), state) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	redirect := oauth.WebAuthorizeURL(github.OAuthAuthorizeParams{State: state})
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}

func (a *Application) handleGitHubWebCallback(w http.ResponseWriter, r *http.Request) {
	oauth := a.githubOAuth()
	if oauth == nil || !oauth.WebFlowEnabled() {
		http.Error(w, "OAuth web flow is not configured", http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		http.Error(w, "missing code/state", http.StatusBadRequest)
		return
	}
	if !a.OAuthStateVerify(SessionFromContext(r), state) {
		http.Error(w, "invalid OAuth state", http.StatusForbidden)
		return
	}
	tr, err := oauth.ExchangeWebCode(r.Context(), code, "")
	if err != nil {
		http.Redirect(w, r, "/projects?error="+urlQueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	a.finishGitHubLogin(w, r, tr, "oauth_web")
}

func (a *Application) handleGitHubDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := a.ghAccountStore().Disconnect(r.Context(), r.PathValue("id")); err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"disconnected": true})
}

func (a *Application) handleGitHubReauth(w http.ResponseWriter, r *http.Request) {
	// Re-authorization = new device flow attempt; report current status so the UI
	// restarts the flow. Marking the account keeps prior history until replaced.
	acct, err := a.ghAccountStore().Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	_ = a.ghAccountStore().MarkStatus(r.Context(), acct.ID, "reauth_required", "manual re-authorization requested")
	ghWriteJSON(w, http.StatusOK, acct)
}

func (a *Application) handleGitHubEnvAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Login    string `json:"login"`
		TokenEnv string `json:"token_env"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	req.TokenEnv = strings.TrimSpace(req.TokenEnv)
	if req.TokenEnv == "" || strings.ContainsAny(req.TokenEnv, ";|&$`") {
		http.Error(w, "valid token_env required", http.StatusBadRequest)
		return
	}
	if os.Getenv(req.TokenEnv) == "" {
		http.Error(w, "environment variable "+req.TokenEnv+" is not set", http.StatusBadRequest)
		return
	}
	acct, err := a.ghAccountStore().SaveEnvAccount(r.Context(), strings.TrimSpace(req.Login), req.TokenEnv)
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	// Validate the token immediately; report failures without storing secrets.
	cfg := a.currentConfig().GitHub
	client := github.NewClientWithToken(cfg, a.Redactor, os.Getenv(req.TokenEnv))
	if login, accountType, lErr := client.OwnerLogin(r.Context()); lErr == nil {
		if strings.TrimSpace(acct.Login) == "" {
			if updated, uErr := a.ghAccountStore().SaveEnvAccount(r.Context(), login, req.TokenEnv); uErr == nil {
				acct = updated
			}
		}
		_ = accountType
		_ = a.ghAccountStore().MarkStatus(r.Context(), acct.ID, "active", "")
	} else {
		_ = a.ghAccountStore().MarkStatus(r.Context(), acct.ID, "reauth_required", "token validation failed")
	}
	ghWriteJSON(w, http.StatusOK, acct)
}

func (a *Application) handleGitHubRateLimit(w http.ResponseWriter, r *http.Request) {
	client, err := a.ghAPIClient(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	snap, err := client.FetchRateLimit(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, snap)
}

// --- Repository browser handlers ---

func (a *Application) handleGitHubRepositories(w http.ResponseWriter, r *http.Request) {
	client, err := a.ghAPIClient(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	page := parseIntDefault(r.URL.Query().Get("page"), 1)
	perPage := parseIntDefault(r.URL.Query().Get("per_page"), 30)
	visibility := r.URL.Query().Get("visibility") // all|public|private
	repos, err := client.ListRepositoriesFiltered(r.Context(), page, perPage, visibility)
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"page": page, "per_page": perPage, "repositories": repos})
}

func (a *Application) handleGitHubSearch(w http.ResponseWriter, r *http.Request) {
	client, err := a.ghAPIClient(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		http.Error(w, "q required", http.StatusBadRequest)
		return
	}
	repos, err := client.SearchRepositories(r.Context(), query, 20)
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (a *Application) handleGitHubRepoInfo(w http.ResponseWriter, r *http.Request) {
	client, err := a.ghAPIClient(r.Context())
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	repo, err := client.RepositoryInfo(r.Context(), r.PathValue("ownerRepo"))
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, repo)
}

// --- Project operation handlers ---

func (a *Application) ops() *projects.Operations {
	return a.ProjectOps
}

func (a *Application) handleProjectClone(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OwnerRepo string `json:"owner_repo"`
		LocalPath string `json:"local_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	ctx, cancel := projects.WithTimeout(r.Context())
	defer cancel()
	proj, err := a.ops().Clone(ctx, projects.CloneInput{OwnerRepo: in.OwnerRepo, LocalPath: in.LocalPath})
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, proj)
}

func (a *Application) handleProjectCopy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TargetPath   string `json:"target_path"`
		KeepHistory  bool   `json:"keep_history"`
		KeepRemote   bool   `json:"keep_remote"`
		AllowReplace bool   `json:"allow_replace"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	proj, err := a.ops().Copy(r.Context(), projects.CopyOptions{
		ProjectID:    r.PathValue("id"),
		TargetPath:   in.TargetPath,
		KeepHistory:  in.KeepHistory,
		KeepRemote:   in.KeepRemote,
		AllowReplace: in.AllowReplace,
	})
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, proj)
}

func (a *Application) handleProjectFork(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projects.WithTimeout(r.Context())
	defer cancel()
	proj, err := a.ops().ForkRepo(ctx, r.PathValue("id"), true)
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, proj)
}

func (a *Application) handleProjectPull(w http.ResponseWriter, r *http.Request) {
	res, err := a.ops().Pull(r.Context(), r.PathValue("id"))
	if err != nil {
		writeSyncError(w, res, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, res)
}

func (a *Application) handleProjectPush(w http.ResponseWriter, r *http.Request) {
	res, err := a.ops().Push(r.Context(), r.PathValue("id"))
	if err != nil {
		writeSyncError(w, res, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, res)
}

func (a *Application) handleProjectStatus(w http.ResponseWriter, r *http.Request) {
	p, st, err := a.Projects.SyncStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, projects.ErrProjectNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		// Real project with a failing working tree: surface state + error.
		writeJSON(w, http.StatusOK, map[string]any{"project": p, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": p, "status": st})
}

func (a *Application) handleProjectBranches(w http.ResponseWriter, r *http.Request) {
	branches, def, err := a.ops().ListBranches(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"branches": branches, "default": def})
}

func (a *Application) handleProjectBranchAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action string `json:"action"` // create|switch|delete
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var opErr error
	switch in.Action {
	case "create":
		opErr = a.ops().CreateBranch(r.Context(), r.PathValue("id"), in.Name)
	case "switch":
		opErr = a.ops().SwitchBranch(r.Context(), r.PathValue("id"), in.Name)
	case "delete":
		opErr = a.ops().DeleteBranch(r.Context(), r.PathValue("id"), in.Name)
	default:
		http.Error(w, "invalid action", http.StatusBadRequest)
		return
	}
	if opErr != nil {
		writeGitHubError(w, opErr)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Application) handleProjectWorktrees(w http.ResponseWriter, r *http.Request) {
	wts, err := a.ops().ListWorktrees(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	ghWriteJSON(w, http.StatusOK, map[string]any{"worktrees": wts})
}

func (a *Application) handleProjectWorktreeAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action string `json:"action"` // add|remove
		Branch string `json:"branch"`
		Path   string `json:"path"`
		Force  bool   `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	switch in.Action {
	case "add":
		wt, err := a.ops().AddWorktree(r.Context(), r.PathValue("id"), in.Branch, in.Path)
		if err != nil {
			writeGitHubError(w, err)
			return
		}
		ghWriteJSON(w, http.StatusOK, wt)
	case "remove":
		if err := a.ops().RemoveWorktree(r.Context(), r.PathValue("id"), in.Path, in.Force); err != nil {
			writeGitHubError(w, err)
			return
		}
		ghWriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.Error(w, "invalid action", http.StatusBadRequest)
	}
}

// handleProjectLaunchAgent creates an approved-to-enqueue task bound to the project's
// working directory, reusing the existing task pipeline (worktree isolation, sandbox,
// writer locks, Critic verification, PUBLISH approvals).
func (a *Application) handleProjectLaunchAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Agent       string `json:"agent"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Worktree    string `json:"worktree_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if in.Title == "" || in.Description == "" {
		http.Error(w, "title and description required", http.StatusBadRequest)
		return
	}
	projectID := r.PathValue("id")
	if _, err := a.Projects.Get(r.Context(), projectID); err != nil {
		writeGitHubError(w, err)
		return
	}
	agent := strings.TrimSpace(in.Agent)
	if agent != "" && agent != "native" {
		if _, ok := a.Agents.Get(agent); !ok {
			http.Error(w, "unknown agent: "+agent, http.StatusBadRequest)
			return
		}
	}
	t, err := a.Tasks.CreateDraft(r.Context(), tasks.DraftInput{
		ProjectID:     projectID,
		Title:         in.Title,
		Description:   in.Description,
		AssignedAgent: agent,
	})
	if err != nil {
		writeGitHubError(w, err)
		return
	}
	// Advance draft -> awaiting approval so the standard explicit-approval UI flow applies.
	if _, err := a.Tasks.Transition(r.Context(), t.ID, domain.TaskAwaitingApproval, "submitted from Projects UI"); err != nil {
		writeGitHubError(w, err)
		return
	}
	a.Store.RecordAudit(r.Context(), "task", "launch_from_project", domain.UserIDFromContext(r.Context()), "task", t.ID, "ok", map[string]any{
		"project_id": projectID, "agent": agent,
	})
	ghWriteJSON(w, http.StatusCreated, t)
}

// --- helpers ---

func ghWriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func parseIntDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return def
		}
		n = n*10 + int(ch-'0')
		if n > 1_000_000 {
			return def
		}
	}
	if n == 0 {
		return def
	}
	return n
}

func urlQueryEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, " ", "+"), "\n", " ")
}

// writeGitHubError maps sentinel errors to precise HTTP statuses without leaking tokens.
func writeGitHubError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, github.ErrTokenMissing), errors.Is(err, github.ErrNoConnectedAccount):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, github.ErrAccountReauth):
		http.Error(w, err.Error(), http.StatusUnauthorized)
	case errors.Is(err, projects.ErrTargetExists), errors.Is(err, projects.ErrOperationLocked),
		errors.Is(err, projects.ErrBranchInUse), errors.Is(err, projects.ErrPushAccessDenied):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, git.ErrDirtyWorkingTree), errors.Is(err, git.ErrDivergedBranch), errors.Is(err, git.ErrMergeConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, security.ErrPathTraversal):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, github.ErrDeviceFlowPending), errors.Is(err, github.ErrDeviceFlowSlowDown):
		ghWriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
	default:
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
}

func writeSyncError(w http.ResponseWriter, res projects.SyncResult, err error) {
	if res.Project.ID != "" {
		// Return the freshest status with the error surfaced, so the UI can show the tree state.
		ghWriteJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "result": res})
		return
	}
	writeGitHubError(w, err)
}
