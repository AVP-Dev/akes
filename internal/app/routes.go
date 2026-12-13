package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execruntime"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/hybrid"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/scheduler"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/speech"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/terminal"
	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
	"github.com/AVP-Dev/akes/internal/usage"
	"github.com/AVP-Dev/akes/internal/web"
)

func (a *Application) mountWebRoutes() {
	a.Web.SetPageDataLoader(a.loadPageData)
	a.Web.RegisterExtraRoutes(func(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc) {
		a.registerGitHubRoutes(mux, authWrap)
		// Conversations & Agent Loop
		mux.HandleFunc("POST /conversations", authWrap(a.handleCreateConversation))
		mux.HandleFunc("GET /api/conversations", authWrap(a.handleListConversations))
		mux.HandleFunc("POST /conversations/{id}/delete", authWrap(a.handleDeleteConversation))
		mux.HandleFunc("POST /conversations/clear", authWrap(a.handleClearConversationHistory))
		mux.HandleFunc("POST /conversations/{id}/rename", authWrap(a.handleRenameConversation))
		mux.HandleFunc("POST /conversations/{id}/pin", authWrap(a.handlePinConversation))
		mux.HandleFunc("POST /conversations/{id}/project", authWrap(a.handleBindConversationProject))
		mux.HandleFunc("POST /api/conversations/{id}/messages", authWrap(a.handlePostMessage))
		mux.HandleFunc("POST /api/conversations/{id}/messages/{msgId}/delete", authWrap(a.handleDeleteMessage))
		mux.HandleFunc("POST /api/conversations/{id}/messages/{msgId}/retry", authWrap(a.handleRetryMessage))
		mux.HandleFunc("POST /api/conversations/{id}/messages/{msgId}/edit", authWrap(a.handleEditMessage))
		mux.HandleFunc("POST /api/chat", authWrap(a.handlePostMessage))
		mux.HandleFunc("GET /api/conversations/{id}/stream", authWrap(a.handleStreamConversation))
		mux.HandleFunc("GET /api/conversations/{id}/debug-context", authWrap(a.handleGetPromptDiagnostic))
		mux.HandleFunc("POST /api/conversations/{id}/stop", authWrap(a.handleStopConversation))
		mux.HandleFunc("POST /api/conversations/{id}/steer", authWrap(a.handleSteerConversation))
		mux.HandleFunc("GET /api/sync", authWrap(a.handleSyncState))
		mux.HandleFunc("POST /api/reader/fetch", authWrap(a.handleReaderFetch))
		mux.HandleFunc("POST /api/reader/translate", authWrap(a.handleReaderTranslate))
		mux.HandleFunc("POST /api/reader/summarize", authWrap(a.handleReaderSummarize))
		mux.HandleFunc("GET /api/conversations/{id}/export", authWrap(a.handleExportConversation))
		mux.HandleFunc("POST /api/tools/toggle", authWrap(a.handleToggleToolGroup))
		mux.HandleFunc("POST /api/terminal/actions/{id}/approve", authWrap(a.handleApproveTerminalAction))
		mux.HandleFunc("POST /api/terminal/actions/{id}/reject", authWrap(a.handleRejectTerminalAction))

		// Attachments, Generated Artifacts & Speech ASR
		mux.HandleFunc("POST /api/attachments", authWrap(a.handleUploadAttachment))
		mux.HandleFunc("GET /attachments/{id}", authWrap(a.handleServeAttachment))
		mux.HandleFunc("GET /artifacts/{id}", authWrap(a.handleServeArtifact))
		mux.HandleFunc("GET /api/execution/capabilities", authWrap(a.handleExecutionCapabilities))
		mux.HandleFunc("POST /api/system/check", authWrap(a.handleSystemCheck))
		mux.HandleFunc("GET /api/version/check", authWrap(a.handleVersionCheck))
		mux.HandleFunc("POST /api/version/update", a.Web.RequireAdmin(a.handleVersionUpdate))
		mux.HandleFunc("POST /api/version/auto-update", a.Web.RequireAdmin(a.handleSetAutoUpdate))
		mux.HandleFunc("GET /api/capabilities", a.handleCapabilities)
		mux.HandleFunc("GET /api/client/bridges", authWrap(a.handleListClientBridges))
		mux.HandleFunc("POST /api/client/bridges", authWrap(a.handleCreateClientBridge))
		mux.HandleFunc("POST /api/client/bridges/{id}/revoke", authWrap(a.handleRevokeClientBridge))
		mux.HandleFunc("GET /api/client/bridge", a.handleClientBridgeWS)
		mux.HandleFunc("POST /api/speech/transcribe", authWrap(a.handleTranscribe))

		// Projects
		mux.HandleFunc("GET /api/fs/browse", authWrap(a.handleBrowseFS))
		mux.HandleFunc("POST /projects", authWrap(a.handleCreateProject))
		mux.HandleFunc("POST /projects/areas", authWrap(a.handleCreateWorkspaceArea))
		mux.HandleFunc("POST /projects/github", authWrap(a.handleRegisterGitHubProject))
		mux.HandleFunc("POST /projects/{id}/sync", authWrap(a.handleSyncProject))
		mux.HandleFunc("POST /projects/{id}/config", authWrap(a.handleUpdateProjectConfig))

		// Tasks & Approvals
		mux.HandleFunc("POST /tasks", authWrap(a.handleCreateTask))
		mux.HandleFunc("POST /automations", authWrap(a.handleCreateAutomation))
		mux.HandleFunc("POST /automations/{id}", authWrap(a.handleUpdateAutomation))
		mux.HandleFunc("POST /automations/{id}/toggle", authWrap(a.handleToggleAutomation))
		mux.HandleFunc("POST /automations/{id}/delete", authWrap(a.handleDeleteAutomation))
		mux.HandleFunc("POST /automations/{id}/notifications", authWrap(a.handleAutomationNotificationMode))
		mux.HandleFunc("POST /automations/telegram/link", authWrap(a.handleAutomationTelegramLink))
		mux.HandleFunc("POST /automations/telegram/test", authWrap(a.handleAutomationTelegramTest))
		mux.HandleFunc("POST /automations/telegram/disconnect", authWrap(a.handleAutomationTelegramDisconnect))
		mux.HandleFunc("POST /automations/telegram/bot", a.Web.RequireAdmin(a.handleAutomationTelegramBot))
		mux.HandleFunc("POST /tasks/{id}/approve", authWrap(a.handleApproveTask))
		mux.HandleFunc("POST /tasks/{id}/cancel", authWrap(a.handleCancelTask))
		mux.HandleFunc("POST /tasks/{id}/reopen", authWrap(a.handleReopenTask))
		mux.HandleFunc("POST /tasks/{id}/retry-review", authWrap(a.handleRetryReview))
		mux.HandleFunc("POST /tasks/{id}/switch-executor", authWrap(a.handleSwitchExecutor))
		mux.HandleFunc("POST /tasks/{id}/publish", authWrap(a.handlePublishTask))
		mux.HandleFunc("GET /tasks/{id}/diff", authWrap(a.handleTaskDiff))
		mux.HandleFunc("GET /tasks/{id}/log", authWrap(a.handleTaskLog))
		mux.HandleFunc("GET /tasks/{id}/review", authWrap(a.handleTaskReview))
		mux.HandleFunc("GET /tasks/{id}/gates", authWrap(a.handleTaskGates))
		mux.HandleFunc("POST /tasks/{id}/evidence", authWrap(a.handleTaskEvidence))

		// Memory
		mux.HandleFunc("POST /memory", authWrap(a.handleSaveMemory))
		mux.HandleFunc("POST /memory/archive-all", authWrap(a.handleArchiveAllMemory))
		mux.HandleFunc("POST /memory/{id}/activate", authWrap(a.handleActivateMemory))
		mux.HandleFunc("POST /memory/{id}/archive", authWrap(a.handleArchiveMemory))
		mux.HandleFunc("POST /memory/{id}/delete", authWrap(a.handleDeleteMemory))

		// Agents
		mux.HandleFunc("POST /agents/{name}/check", authWrap(a.handleCheckAgent))
		mux.HandleFunc("POST /agents/{name}/revoke", authWrap(a.handleRevokeAgentAuth))

		// Settings & Backup (system-wide settings & backup restricted to Admin)
		mux.HandleFunc("POST /settings", a.Web.RequireAdmin(a.handleUpdateSettings))
		mux.HandleFunc("GET /api/local-models/catalog", a.Web.RequireAdmin(a.handleLocalModelCatalog))
		mux.HandleFunc("GET /api/local-models/updates", a.Web.RequireAdmin(a.handleLocalModelUpdates))
		mux.HandleFunc("GET /api/local-models", a.Web.RequireAdmin(a.handleLocalModelList))
		mux.HandleFunc("GET /api/local-models/runtimes", a.Web.RequireAdmin(a.handleLocalRuntimeList))
		mux.HandleFunc("POST /api/local-models/install", a.Web.RequireAdmin(a.handleLocalModelInstall))
		mux.HandleFunc("POST /api/local-models/import", a.Web.RequireAdmin(a.handleLocalModelImport))
		mux.HandleFunc("GET /api/local-models/progress", a.Web.RequireAdmin(a.handleLocalModelProgress))
		mux.HandleFunc("POST /api/local-models/cancel", a.Web.RequireAdmin(a.handleLocalModelCancel))
		mux.HandleFunc("POST /api/local-models/activate", a.Web.RequireAdmin(a.handleLocalModelActivate))
		mux.HandleFunc("POST /api/local-models/deactivate", a.Web.RequireAdmin(a.handleLocalModelDeactivate))
		mux.HandleFunc("POST /api/local-models/delete", a.Web.RequireAdmin(a.handleLocalModelDelete))
		mux.HandleFunc("POST /api/local-models/settings", a.Web.RequireAdmin(a.handleLocalDecisionSettings))
		mux.HandleFunc("POST /api/local-models/runtimes/delete", a.Web.RequireAdmin(a.handleLocalRuntimeDelete))
		mux.HandleFunc("GET /api/decision/cloudflare", a.Web.RequireAdmin(a.handleCloudflareDecisionGet))
		mux.HandleFunc("POST /api/decision/cloudflare/settings", a.Web.RequireAdmin(a.handleCloudflareDecisionSettings))
		mux.HandleFunc("POST /api/decision/cloudflare/test", a.Web.RequireAdmin(a.handleCloudflareDecisionTest))
		mux.HandleFunc("POST /api/decision/cloudflare/catalog/refresh", a.Web.RequireAdmin(a.handleCloudflareDecisionCatalogRefresh))

		// Admin Panel (admin role only)
		mux.HandleFunc("POST /admin/users", a.Web.RequireAdmin(a.handleAdminCreateUser))
		mux.HandleFunc("POST /admin/users/{id}/block", a.Web.RequireAdmin(a.handleAdminBlockUser))
		mux.HandleFunc("POST /admin/users/{id}/unblock", a.Web.RequireAdmin(a.handleAdminUnblockUser))
		mux.HandleFunc("POST /admin/users/{id}/reset-password", a.Web.RequireAdmin(a.handleAdminResetPassword))
		mux.HandleFunc("POST /admin/users/{id}/revoke-sessions", a.Web.RequireAdmin(a.handleAdminRevokeSessions))
		mux.HandleFunc("POST /admin/users/{id}/limits", a.Web.RequireAdmin(a.handleAdminUpdateUserLimits))
		mux.HandleFunc("POST /admin/system/limits", a.Web.RequireAdmin(a.handleAdminUpdateSystemLimits))
		mux.HandleFunc("POST /admin/maintenance/integrity", a.Web.RequireAdmin(a.handleAdminIntegrityCheck))

		a.mountProviderRoutes(mux, authWrap)
	})
}

func (a *Application) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	cfgSnap := a.currentConfig()
	mode := strings.ToLower(strings.TrimSpace(cfgSnap.Server.RuntimeMode))
	if mode != "desktop" {
		mode = "server"
	}
	sandboxBackend := strings.TrimSpace(cfgSnap.Sandbox.EffectiveBackend(cfgSnap.Execution.SandboxMode))
	var sandboxVerified bool
	if a.ExecRuntime != nil {
		caps := a.ExecRuntime.ProbeCapabilities(r.Context())
		if string(caps.SandboxBackend) != "" {
			sandboxBackend = string(caps.SandboxBackend)
		}
		sandboxVerified = caps.SandboxVerified
	}
	vaultSource := ""
	if a.Vault != nil {
		vaultSource = a.Vault.Status.Source
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"core_version":     buildinfo.Current().Version,
		"api_version":      1,
		"mode":             mode,
		"os":               runtime.GOOS,
		"arch":             runtime.GOARCH,
		"sandbox_backend":  sandboxBackend,
		"sandbox_verified": sandboxVerified,
		"hybrid_supported": true,
		"desktop_handoff":  a.Web != nil && a.Web.DesktopHandoffEnabled(),
		"vault_source":     vaultSource,
	})
}

func (a *Application) handleListClientBridges(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil || a.Hybrid == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	list, err := a.Hybrid.ListBridges(r.Context(), u.ID)
	if err != nil {
		http.Error(w, "failed to list client bridges", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"bridges": list})
}

func (a *Application) handleCreateClientBridge(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil || a.Hybrid == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body struct {
		Name    string `json:"name"`
		FSRead  bool   `json:"fs_read"`
		FSWrite bool   `json:"fs_write"`
		CLIExec bool   `json:"cli_exec"`
	}
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&body); err != nil {
			http.Error(w, "invalid JSON payload", http.StatusBadRequest)
			return
		}
	} else {
		body.Name = r.FormValue("name")
		body.FSRead = r.FormValue("fs_read") == "1" || strings.EqualFold(r.FormValue("fs_read"), "true")
		body.FSWrite = r.FormValue("fs_write") == "1" || strings.EqualFold(r.FormValue("fs_write"), "true")
		body.CLIExec = r.FormValue("cli_exec") == "1" || strings.EqualFold(r.FormValue("cli_exec"), "true")
	}
	bridge, rawToken, err := a.Hybrid.PairBridge(r.Context(), u.ID, body.Name, hybrid.CapabilitySet{
		FSRead:  body.FSRead,
		FSWrite: body.FSWrite,
		CLIExec: body.CLIExec,
	})
	if err != nil {
		http.Error(w, "failed to pair client bridge", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"bridge": bridge,
		"token":  rawToken,
	})
}

func (a *Application) handleRevokeClientBridge(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil || a.Hybrid == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "bridge id is required", http.StatusBadRequest)
		return
	}
	if err := a.Hybrid.RevokeBridge(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, hybrid.ErrBridgeNotFound) {
			http.Error(w, "bridge not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to revoke bridge", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "revoked", "id": id})
}

func (a *Application) handleClientBridgeWS(w http.ResponseWriter, r *http.Request) {
	if a.Hybrid == nil {
		http.Error(w, "client bridge unsupported", http.StatusNotFound)
		return
	}
	a.Hybrid.ServeBridgeWS(w, r)
}

func filterTasksForQuery(items []tasks.Task, query string) []tasks.Task {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return items
	}
	filtered := make([]tasks.Task, 0, len(items))
	for _, item := range items {
		searchable := strings.ToLower(strings.Join([]string{item.Title, item.Description, item.Summary, item.ID}, " "))
		if strings.Contains(searchable, query) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func (a *Application) loadPageData(ctx context.Context, section string, r *http.Request) any {
	switch section {
	case "sidebar_convs":
		convs, _ := a.Conversation.ListSidebarConversations(ctx, 30)
		return convs
	case "sidebar_tasks":
		list, _ := a.Tasks.List(ctx, "", "", 30)
		return list
	case "admin":
		return a.loadAdminPageData(ctx)
	case "chat":
		convs, _ := a.Conversation.ListSidebarConversations(ctx, 30)
		projs, _ := a.Projects.List(ctx, "")
		convID := strings.TrimSpace(r.URL.Query().Get("conv"))
		var activeConv conversation.Conversation
		var msgs []conversation.StoredMessage
		var relatedTasks []tasks.Task
		if convID != "" {
			if c, err := a.Conversation.GetConversation(ctx, convID); err == nil {
				activeConv = c
				msgs, _ = a.Conversation.ListMessages(ctx, convID, 200)
				if c.ProjectID != "" {
					relatedTasks, _ = a.Tasks.List(ctx, c.ProjectID, "", 10)
				}
			}
		}
		conns, _ := a.Providers.ListConnections(ctx)
		activeRole, hasRole, _ := a.Providers.ResolveEffectiveRole(ctx, "conversation", activeConv.ProjectID, activeConv.ID, "")
		activeExec, hasExec, _ := a.Providers.ResolveEffectiveRole(ctx, "executor", activeConv.ProjectID, activeConv.ID, "")
		cfgSnap := a.currentConfig()
		execVal := cfgSnap.Execution.DefaultExecutor
		if hasExec && activeExec.ExecutorName != "" {
			execVal = activeExec.ExecutorName
		}
		activeConnID := activeRole.ConnectionID
		activeModelID := activeRole.ModelID
		if activeConnID == "" {
			for _, c := range conns {
				if c.Enabled {
					activeConnID = c.ID
					if activeModelID == "" {
						activeModelID = c.ModelID
					}
					break
				}
			}
		} else if activeModelID == "" {
			for _, c := range conns {
				if c.ID == activeConnID {
					activeModelID = c.ModelID
					break
				}
			}
		}
		totalTokens := 0
		for _, m := range msgs {
			totalTokens += m.TokenInput + m.TokenOutput
		}
		var modelOptions []string
		for _, conn := range conns {
			if activeConnID == conn.ID {
				modelOptions = a.chatModelOptions(ctx, conn, a.cachedProviderModelsCtx(ctx, conn.ID), activeModelID)
				break
			}
		}
		showOnboarding := len(conns) == 0 && !a.isOnboardingSkipped(ctx, domain.UserIDFromContext(ctx))
		pipelineSettings, _ := capabilities.Load(ctx, a.Store.DB())
		var pendingActions []*terminal.PendingAction
		if a.TerminalActions != nil && activeConv.ID != "" {
			pendingActions = a.TerminalActions.GetPendingForConversation(domain.UserIDFromContext(ctx), activeConv.ID)
		}
		var messageAttachmentIDs []string
		for _, msg := range msgs {
			messageAttachmentIDs = append(messageAttachmentIDs, msg.AttachmentIDs...)
		}
		messageAttachments, _ := a.Attachments.GetMany(ctx, messageAttachmentIDs)
		messageArtifacts := make(map[string][]execruntime.Artifact)
		if a.ExecRuntime != nil && activeConv.ID != "" {
			if arts, aErr := a.ExecRuntime.ListConversationArtifacts(ctx, activeConv.ID); aErr == nil {
				for _, art := range arts {
					if art.MessageID != "" {
						messageArtifacts[art.MessageID] = append(messageArtifacts[art.MessageID], art)
					}
				}
			}
		}
		return map[string]any{
			"Conversations":      convs,
			"ActiveConv":         activeConv,
			"Messages":           msgs,
			"MessageAttachments": messageAttachments,
			"MessageArtifacts":   messageArtifacts,
			"PendingActions":     pendingActions,
			"TotalTokens":        formatTokenCount(totalTokens),
			"Projects":           projs,
			"RelatedTasks":       relatedTasks,
			"Connections":        conns,
			"ActiveModelConnID":  activeConnID,
			"ActiveModelID":      activeModelID,
			"ActiveModels":       modelOptions,
			"HasModelOverride":   hasRole && activeRole.ScopeType == "conversation",
			"ActiveExecutor":     execVal,
			"Agents":             a.Agents.DetectAll(ctx),
			"ShowOnboarding":     showOnboarding,
			"Presets":            providers.BuiltinPresets,
			"IsRunning":          a.Conversation.IsRunning(activeConv.ID),
			"ASREnabled":         a.getASR().Enabled(),
			"WebToolsEnabled":    !pipelineSettings.LocalOnly && a.isToolGroupEnabled(ctx, "web"),
			"LocalOnly":          pipelineSettings.LocalOnly,
			"HostToolsEnabled":   !pipelineSettings.LocalOnly && a.isToolGroupEnabled(ctx, "host"),
		}

	case "projects":
		q := r.URL.Query().Get("q")
		projs, _ := a.Projects.List(ctx, q)
		type projectView struct {
			Project    projects.Project
			ChecksJSON string
		}
		type projectGroup struct {
			Name     string
			Projects []projectView
		}
		views := make([]projectView, 0, len(projs))
		for _, p := range projs {
			cj := "[]"
			if len(p.Checks) > 0 {
				if b, err := json.MarshalIndent(p.Checks, "", "  "); err == nil {
					cj = string(b)
				}
			}
			views = append(views, projectView{Project: p, ChecksJSON: cj})
		}
		grouped := make(map[string][]projectView)
		for _, v := range views {
			area := v.Project.WorkspaceArea
			if area == "" {
				area = "Other"
			}
			grouped[area] = append(grouped[area], v)
		}
		areaNames := make([]string, 0, len(grouped))
		for area := range grouped {
			areaNames = append(areaNames, area)
		}
		sort.Strings(areaNames)
		projectGroups := make([]projectGroup, 0, len(areaNames))
		for _, area := range areaNames {
			projectGroups = append(projectGroups, projectGroup{Name: area, Projects: grouped[area]})
		}
		ghAccounts, _ := a.ghAccountStore().List(ctx)
		areas, _ := a.Projects.ListWorkspaceAreas(ctx)
		cfgSnap := a.currentConfig()
		return map[string]any{
			"Projects":       views,
			"ProjectGroups":  projectGroups,
			"WorkspaceAreas": areas,
			"Agents":         a.Agents.DetectAll(ctx),
			"Query":          q,
			"View":           r.URL.Query().Get("view"),
			"GitHub": map[string]any{
				"Accounts":         ghAccounts,
				"Connected":        len(ghAccounts) > 0,
				"ClientIDSet":      strings.TrimSpace(cfgSnap.GitHub.ClientID) != "" || strings.TrimSpace(cfgSnap.GitHub.DeviceClientID) != "",
				"WebFlowAvailable": strings.TrimSpace(cfgSnap.GitHub.ClientID) != "" && strings.TrimSpace(config.ResolveSecret(cfgSnap.GitHub.ClientSecret, cfgSnap.GitHub.ClientSecretEnv)) != "",
			},
		}

	case "automations":
		var jobs []scheduler.Job
		var runs []scheduler.Run
		var telegramLinked bool
		telegramTokenConfigured, telegramBotUsername, telegramSettingsErr := automationBotSettingsStatus(ctx, a.Store)
		if a.Scheduler != nil {
			jobs, _ = a.Scheduler.List(ctx)
			runs, _ = a.Scheduler.RecentRuns(ctx)
			telegramLinked = a.Scheduler.TelegramLinked(ctx)
			if a.Redactor != nil {
				for i := range jobs {
					jobs[i].LastError = a.Redactor.Redact(jobs[i].LastError)
				}
			}
		}
		projs, _ := a.Projects.List(ctx, "")
		return map[string]any{
			"Jobs": jobs, "Projects": projs, "Runs": runs,
			"TelegramAvailable": a.Telegram != nil, "TelegramLinked": telegramLinked,
			"TelegramTestSent":        r.URL.Query().Get("telegram") == "test-sent",
			"TelegramBotSaved":        r.URL.Query().Get("telegram") == "bot-saved",
			"TelegramBotChecked":      r.URL.Query().Get("telegram") == "bot-checked",
			"TelegramBotCheckFailed":  r.URL.Query().Get("telegram") == "bot-check-failed",
			"TelegramRestartRequired": r.URL.Query().Get("telegram") == "restart-required",
			"TelegramTokenMissing":    r.URL.Query().Get("telegram") == "token-missing",
			"TelegramCheckUsername":   r.URL.Query().Get("bot"),
			"TelegramTokenConfigured": telegramTokenConfigured,
			"TelegramBotUsername":     telegramBotUsername,
			"TelegramSettingsError":   telegramSettingsErr != nil,
			"TelegramManagedByConfig": a.currentConfig().Telegram.Enabled,
		}

	case "tasks":
		st := domain.TaskStatus(r.URL.Query().Get("status"))
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		list, _ := a.Tasks.List(ctx, "", st, 50)
		list = filterTasksForQuery(list, query)
		projs, _ := a.Projects.List(ctx, "")
		agentsList := a.Agents.DetectAll(ctx)
		cfgSnap := a.currentConfig()
		sbKind := security.DetectSandbox(cfgSnap.Execution.SandboxMode)
		type taskView struct {
			Task             tasks.Task
			Executions       []tasks.Execution
			Events           []tasks.Event
			LatestReview     *review.StoredReview
			AcceptanceGate   tasks.AcceptanceGate
			VerificationGate tasks.GateResult
		}
		views := make([]taskView, 0, len(list))
		for _, t := range list {
			ex, _ := a.Tasks.ListExecutions(ctx, t.ID)
			ev, _ := a.Tasks.ListEvents(ctx, t.ID)
			var latestRev *review.StoredReview
			if a.Reviews != nil {
				if rev, rErr := a.Reviews.LatestForTask(ctx, t.ID); rErr == nil {
					latestRev = &rev
				}
			}
			acceptance, _ := a.Tasks.AcceptanceReadiness(ctx, t.ID)
			verification, _ := a.Tasks.VerificationGate(ctx, t.ID)
			views = append(views, taskView{Task: t, Executions: ex, Events: ev, LatestReview: latestRev, AcceptanceGate: acceptance, VerificationGate: verification})
		}
		return map[string]any{
			"Tasks":           views,
			"Projects":        projs,
			"Agents":          agentsList,
			"SandboxDetected": string(sbKind),
			"AllowUnisolated": cfgSnap.Execution.AllowUnisolated,
			"FilterStatus":    string(st),
			"Query":           query,
		}

	case "memory":
		q := r.URL.Query().Get("q")
		scope := domain.MemoryScope(r.URL.Query().Get("scope"))
		statusParam := r.URL.Query().Get("status")
		status := domain.MemoryStatus(statusParam)
		includeInactive := false
		if statusParam == "" {
			status = domain.MemoryStatusActive
		} else if statusParam == "all" {
			status = ""
			includeInactive = true
		} else {
			includeInactive = true
		}
		entries, _ := a.Memory.Search(ctx, memory.SearchFilter{
			Query:           q,
			Scope:           scope,
			Status:          status,
			IncludeInactive: includeInactive,
			Limit:           60,
		})
		projs, _ := a.Projects.List(ctx, "")
		return map[string]any{
			"Entries":  entries,
			"Projects": projs,
			"Query":    q,
			"Scope":    string(scope),
			"Status":   statusParam,
		}

	case "agents":
		agentsList := a.Agents.DetectAll(ctx)
		userID := domain.UserIDFromContext(ctx)
		cliStatuses := make(map[string]agents.UserCLIStatus, len(agentsList))
		dataDir := a.currentConfig().Storage.DataDir
		for _, ag := range agentsList {
			cliStatuses[ag.Name] = agents.CheckUserCLIAuth(ctx, a.Store, dataDir, userID, ag.Name, ag.Available)
		}
		nativeModel := ""
		nativeToolsOK := false
		hasLLMKey := false
		if res, err := a.ResolveRoleSnapshot(ctx, llm.RoleTarget{Role: "writer"}); err == nil && res.Provider != nil {
			nativeModel = res.ModelID
			nativeToolsOK = res.Provider.Profile().SupportsTools
			hasLLMKey = true
		}
		cfgSnap := a.currentConfig()
		userExecutor := ""
		if rp, ok, err := a.Providers.ResolveEffectiveRole(ctx, "executor", "", "", ""); err == nil && ok {
			userExecutor = rp.ExecutorName
		}
		return map[string]any{
			"Agents":              agentsList,
			"UserCLIStatuses":     cliStatuses,
			"SandboxDetected":     string(security.DetectSandbox(cfgSnap.Execution.SandboxMode)),
			"AllowedProjectRoots": strings.Join(cfgSnap.Execution.AllowedProjectRoots, ", "),
			"NativeModel":         nativeModel,
			"NativeToolsOK":       nativeToolsOK,
			"HasLLMKey":           hasLLMKey,
			"DefaultExecutor":     cfgSnap.Execution.DefaultExecutor,
			"UserExecutor":        userExecutor,
		}

	case "settings":
		cfgSnap := a.currentConfig()
		conns, _ := a.Providers.ListConnections(ctx)
		roles, _ := a.Providers.ListRoleProfiles(ctx)
		activeRole, _, _ := a.Providers.ResolveEffectiveRole(ctx, "conversation", "", "", "")
		activeConnID := activeRole.ConnectionID
		activeModelID := activeRole.ModelID
		if activeConnID == "" {
			for _, c := range conns {
				if c.Enabled {
					activeConnID = c.ID
					if activeModelID == "" {
						activeModelID = c.ModelID
					}
					break
				}
			}
		}
		usageSum, _ := a.Usage.Summarize(ctx, "")
		userBudget, _, _ := a.Usage.GetBudget(ctx, "")
		quotas, _ := a.Usage.ListQuotas(ctx, "")
		userRules, _ := a.Providers.GetUserRules(ctx)
		lang := resolveRequestLang(ctx, r, cfgSnap.UI.DefaultLanguage)
		var rawNotice, rawError string
		if r != nil && r.URL != nil {
			rawNotice = r.URL.Query().Get("notice")
			rawError = strings.TrimSpace(r.URL.Query().Get("error"))
		}
		tzRes := a.timezoneResolution(ctx)
		return map[string]any{
			"Config":             &cfgSnap,
			"UI":                 cfgSnap.UI,
			"TimezoneName":       tzRes.IANAName,
			"TimezoneSource":     string(tzRes.Source),
			"TimezoneConfigured": cfgSnap.UI.TimezoneSet || strings.TrimSpace(cfgSnap.UI.Timezone) != "",
			"Connections":        conns,
			"ActiveModelConnID":  activeConnID,
			"ActiveModelID":      activeModelID,
			"Presets":            providers.BuiltinPresets,
			"Subscriptions":      providers.BuiltinSubscriptions,
			"RoleProfiles":       roles,
			"Pipeline":           a.capabilitySettingsView(ctx, conns),
			"UsageSummary":       usageSum,
			"UserBudget":         userBudget,
			"UserRules":          userRules,
			"Quotas":             quotas,
			"Notice":             web.TranslateNotice(lang, rawNotice),
			"Error":              rawError,
		}

	case "onboarding":
		step := 2
		if s := strings.TrimSpace(r.URL.Query().Get("step")); s != "" {
			if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 6 {
				step = n
			}
		}
		conns, _ := a.Providers.ListConnections(ctx)
		roles, _ := a.Providers.ListRoleProfiles(ctx)
		return map[string]any{
			"Step":         step,
			"Connections":  conns,
			"Presets":      providers.BuiltinPresets,
			"RoleProfiles": roles,
			"Pipeline":     a.capabilitySettingsView(ctx, conns),
			"Agents":       a.Agents.DetectAll(ctx),
			"User":         domain.UserFromContext(ctx),
		}
	}
	return nil
}

func (a *Application) handleListConversations(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 500 {
		limit = 500
	}
	convs, err := a.Conversation.ListSidebarConversations(r.Context(), limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]map[string]any, 0, len(convs))
	for _, c := range convs {
		out = append(out, map[string]any{
			"id":         c.ID,
			"title":      c.Title,
			"updated_at": c.UpdatedAt,
			"pinned":     c.Pinned,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"conversations": out})
}

func (a *Application) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	pid := strings.TrimSpace(r.FormValue("project_id"))
	title := strings.TrimSpace(r.FormValue("title"))
	lang := a.currentConfig().UI.DefaultLanguage
	if c, err := r.Cookie("akes_lang"); err == nil && (c.Value == "ru" || c.Value == "en") {
		lang = c.Value
	}
	conv, err := a.Conversation.GetOrCreateEmptyDraft(r.Context(), pid, title, lang)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/?conv="+conv.ID, http.StatusSeeOther)
}

func (a *Application) handleBindConversationProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	pid := strings.TrimSpace(r.FormValue("project_id"))
	_ = a.Conversation.UpdateConversationProject(r.Context(), id, pid)
	http.Redirect(w, r, "/?conv="+id, http.StatusSeeOther)
}

func (a *Application) handleClearConversationHistory(w http.ResponseWriter, r *http.Request) {
	if _, err := a.Conversation.ClearHistory(r.Context()); err != nil {
		http.Error(w, "failed to clear conversation history", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Application) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_ = a.Conversation.DeleteConversation(r.Context(), id)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Application) handleRenameConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	title := strings.TrimSpace(r.FormValue("title"))
	if err := a.Conversation.RenameConversation(r.Context(), id, title); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "title": title})
		return
	}
	http.Redirect(w, r, "/?conv="+id, http.StatusSeeOther)
}

func (a *Application) handlePinConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	pinned := r.FormValue("pinned") == "1" || strings.EqualFold(r.FormValue("pinned"), "true")
	if err := a.Conversation.SetConversationPinned(r.Context(), id, pinned); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pinned": pinned})
		return
	}
	http.Redirect(w, r, "/?conv="+id, http.StatusSeeOther)
}

func (a *Application) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	msgID := r.PathValue("msgId")
	if err := a.Conversation.DeleteMessagesFrom(r.Context(), convID, msgID, true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		return
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handleRetryMessage(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	msgID := r.PathValue("msgId")
	msgs, err := a.Conversation.ListMessages(r.Context(), convID, 500)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var targetUser *conversation.StoredMessage
	for i := range msgs {
		if msgs[i].ID == msgID {
			if msgs[i].Role == "user" {
				targetUser = &msgs[i]
			} else {
				for j := i - 1; j >= 0; j-- {
					if msgs[j].Role == "user" {
						targetUser = &msgs[j]
						break
					}
				}
			}
			break
		}
	}
	if targetUser == nil {
		http.Error(w, "user message to retry not found", http.StatusNotFound)
		return
	}
	if a.Conversation.IsRunning(convID) {
		if r.Header.Get("Accept") == "application/json" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "conversation is already running; stop the current response before retrying", "code": "conversation_running"})
			return
		}
		http.Error(w, "conversation is already running", http.StatusConflict)
		return
	}
	if err := a.Conversation.DeleteMessagesFrom(r.Context(), convID, targetUser.ID, true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.Conversation.StartTurnAsync(r.Context(), convID, targetUser.Content, targetUser.AttachmentIDs)
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"conversation_id": convID, "status": "running"})
		return
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handleEditMessage(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	msgID := r.PathValue("msgId")
	newText := strings.TrimSpace(r.FormValue("content"))
	if newText == "" {
		http.Error(w, "content is required", http.StatusBadRequest)
		return
	}
	msgs, err := a.Conversation.ListMessages(r.Context(), convID, 500)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var attIDs []string
	found := false
	for _, m := range msgs {
		if m.ID == msgID && m.Role == "user" {
			found = true
			attIDs = m.AttachmentIDs
			break
		}
	}
	if !found {
		http.Error(w, "user message not found", http.StatusNotFound)
		return
	}
	if a.Conversation.IsRunning(convID) {
		if r.Header.Get("Accept") == "application/json" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "conversation is already running; stop the current response before editing", "code": "conversation_running"})
			return
		}
		http.Error(w, "conversation is already running", http.StatusConflict)
		return
	}
	if err := a.Conversation.DeleteMessagesFrom(r.Context(), convID, msgID, true); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.Conversation.StartTurnAsync(r.Context(), convID, newText, attIDs)
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"conversation_id": convID, "status": "running"})
		return
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handlePostMessage(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	text := r.FormValue("content")
	attRaw := strings.TrimSpace(r.FormValue("attachment_ids"))
	var attIDs []string
	if attRaw != "" {
		for _, id := range strings.Split(attRaw, ",") {
			id = strings.TrimSpace(id)
			if id != "" {
				attIDs = append(attIDs, id)
			}
		}
	}
	if len(attIDs) > 8 {
		http.Error(w, "a message may include up to eight attachments", http.StatusBadRequest)
		return
	}
	if convID == "" {
		conv, err := a.Conversation.CreateConversation(r.Context(), r.FormValue("project_id"), "", a.currentConfig().UI.DefaultLanguage)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		convID = conv.ID
		if cID := strings.TrimSpace(r.FormValue("connection_id")); cID != "" {
			mID := strings.TrimSpace(r.FormValue("model_id"))
			_ = a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "conversation", cID, mID, "")
			_ = a.Providers.SetRoleProfile(r.Context(), "user", "", "conversation", cID, mID, "")
			if mID != "" {
				_, _ = a.Providers.UpdateConnection(r.Context(), cID, providers.UpdateConnectionInput{ModelID: mID})
			}
		}
	}

	async := r.Header.Get("Accept") == "application/json" || r.FormValue("async") == "1"
	turnCtx := r.Context()
	if r.FormValue("diagnostics") == "1" {
		turnCtx = conversation.WithPromptDiagnostics(turnCtx)
	}
	if focus := strings.TrimSpace(r.FormValue("ui_focus")); focus != "" {
		if len(focus) > 2048 {
			focus = focus[:2048]
		}
		turnCtx = domain.WithUIFocus(turnCtx, focus)
	}
	if async {
		if a.Conversation.IsRunning(convID) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "conversation is already running; use steer or stop the current response first", "code": "conversation_running"})
			return
		}
		a.Conversation.StartTurnAsync(turnCtx, convID, text, attIDs)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"conversation_id": convID, "status": "running"})
		return
	}

	if _, err := a.Conversation.RunTurn(turnCtx, convID, text, attIDs); err != nil {
		a.Logger.Error(r.Context(), "conversation turn error", "conv_id", convID, "err", err)
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handleGetPromptDiagnostic(w http.ResponseWriter, r *http.Request) {
	d, err := a.Conversation.GetPromptDiagnostic(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, "diagnostic context not found or expired", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(d)
}

func (a *Application) handleStreamConversation(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if _, err := a.Conversation.GetConversation(r.Context(), convID); err != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	writeChunk := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		flusher.Flush()
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}

	uid := domain.UserIDFromContext(r.Context())
	var afterSeq int64
	if rawLastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawLastID != "" {
		if parsed, pErr := strconv.ParseInt(rawLastID, 10, 64); pErr == nil && parsed > 0 {
			afterSeq = parsed
		}
	} else if rawQ := strings.TrimSpace(r.URL.Query().Get("last_event_id")); rawQ != "" {
		if parsed, pErr := strconv.ParseInt(rawQ, 10, 64); pErr == nil && parsed > 0 {
			afterSeq = parsed
		}
	}
	initial, active, notify, drain, unsub := a.Conversation.SubscribeCursor(convID, afterSeq)
	defer unsub()
	revokedCh, unregStream := a.Web.RegisterUserStream(uid)
	defer unregStream()

	_, initAuthVer, _ := a.Users.GetAuthState(r.Context(), uid)

	if !writeChunk(": connected\n\n") {
		return
	}

	lastSeq := afterSeq
	writeSSEEvent := func(evt conversation.StreamEvent) (done bool, writeOK bool) {
		b, _ := json.Marshal(evt)
		var buf strings.Builder
		if evt.Seq > 0 {
			fmt.Fprintf(&buf, "id: %d\n", evt.Seq)
			if evt.Seq > lastSeq {
				lastSeq = evt.Seq
			}
		}
		fmt.Fprintf(&buf, "data: %s\n\n", b)
		if !writeChunk("%s", buf.String()) {
			return false, false
		}
		return evt.Type == "done" || evt.Type == "error", true
	}

	for _, evt := range initial {
		done, ok := writeSSEEvent(evt)
		if !ok || done {
			return
		}
	}

	if !active {
		// Emit a sync hint if the client connected after a turn finished (or after completed replay TTL expired).
		b, _ := json.Marshal(conversation.StreamEvent{Type: "idle"})
		_ = writeChunk("data: %s\n\n", b)
		return
	}

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()
	revCheck := time.NewTicker(5 * time.Second)
	defer revCheck.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-revCheck.C:
			if uid != "" {
				if st, ver, err := a.Users.GetAuthState(r.Context(), uid); err == nil && (st != string(domain.UserStatusActive) || ver != initAuthVer) {
					a.Conversation.StopByUser(uid)
					a.Web.CloseUserStreams(uid)
					return
				}
			}
		case <-revokedCh:
			b, _ := json.Marshal(conversation.StreamEvent{Type: "error", Error: "session revoked"})
			_ = writeChunk("data: %s\n\n", b)
			return
		case <-keepAlive.C:
			if !writeChunk("event: ping\ndata: {}\n\n") {
				return
			}
		case <-notify:
			events, stillActive := drain(lastSeq)
			for _, evt := range events {
				done, ok := writeSSEEvent(evt)
				if !ok || done {
					return
				}
			}
			if active && !stillActive {
				b, _ := json.Marshal(conversation.StreamEvent{Type: "idle"})
				_ = writeChunk("data: %s\n\n", b)
				return
			}
			active = stillActive
		}
	}
}

func (a *Application) handleStopConversation(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if _, err := a.Conversation.GetConversation(r.Context(), convID); err != nil {
		http.NotFound(w, r)
		return
	}
	stopped := a.Conversation.Stop(convID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"stopped": stopped})
}

func (a *Application) handleSteerConversation(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if _, err := a.Conversation.GetConversation(r.Context(), convID); err != nil {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseForm()
	note := strings.TrimSpace(r.FormValue("content"))
	if note == "" {
		note = strings.TrimSpace(r.FormValue("note"))
	}
	if note == "" {
		http.Error(w, "content required", http.StatusBadRequest)
		return
	}
	steered := a.Conversation.Steer(convID, note)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"steered": steered})
}

func (a *Application) handleSyncState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	convs, err := a.Conversation.ListSidebarConversations(ctx, 30)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp := map[string]any{
		"conversations": convs,
	}
	convID := strings.TrimSpace(r.URL.Query().Get("conv"))
	if convID != "" {
		if conv, err := a.Conversation.GetConversation(ctx, convID); err == nil {
			resp["conversation"] = conv
			activeRole, _, _ := a.Providers.ResolveEffectiveRole(ctx, "conversation", conv.ProjectID, conv.ID, "")
			activeConnID := activeRole.ConnectionID
			activeModelID := activeRole.ModelID
			if conns, cErr := a.Providers.ListConnections(ctx); cErr == nil {
				if activeConnID == "" {
					for _, c := range conns {
						if c.Enabled {
							activeConnID = c.ID
							if activeModelID == "" {
								activeModelID = c.ModelID
							}
							break
						}
					}
				} else if activeModelID == "" {
					for _, c := range conns {
						if c.ID == activeConnID {
							activeModelID = c.ModelID
							break
						}
					}
				}
			}
			resp["active_connection_id"] = activeConnID
			resp["active_model_id"] = activeModelID
			msgs, mErr := a.Conversation.ListMessages(ctx, convID, 120)
			if mErr == nil {
				resp["messages"] = msgs
			}
			resp["running"] = a.Conversation.IsRunning(convID)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (a *Application) handleExportConversation(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	conv, err := a.Conversation.GetConversation(r.Context(), convID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	msgs, err := a.Conversation.ListMessages(r.Context(), convID, 1000)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "chat-"+conv.ID+".json"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"conversation": conv,
			"messages":     msgs,
		})
		return
	}
	var sb strings.Builder
	sb.WriteString("# " + conv.Title + "\n\n")
	sb.WriteString("ID: `" + conv.ID + "` · Создан: " + conv.CreatedAt + "\n\n---\n\n")
	for _, m := range msgs {
		switch m.Role {
		case "user":
			sb.WriteString("## Пользователь\n\n")
		case "assistant":
			label := "Ассистент"
			if m.ModelID != "" {
				label += " (" + m.ModelID + ")"
			}
			sb.WriteString("## " + label + "\n\n")
		case "tool":
			sb.WriteString("### Инструмент: `" + m.ToolName + "`\n\n")
		default:
			sb.WriteString("## " + m.Role + "\n\n")
		}
		sb.WriteString(m.Content + "\n\n")
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "chat-"+conv.ID+".md"))
	_, _ = w.Write([]byte(sb.String()))
}

func formatTokenCount(n int) string {
	if n <= 0 {
		return ""
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return strconv.Itoa(n)
}

func (a *Application) isToolGroupEnabled(ctx context.Context, group string) bool {
	uid := domain.UserIDFromContext(ctx)
	if uid == "" {
		return true
	}
	var raw string
	err := a.Store.DB().QueryRowContext(ctx,
		`SELECT value_json FROM user_settings WHERE user_id = ? AND key = ?`,
		uid, "tools."+group+"_enabled",
	).Scan(&raw)
	if err != nil {
		return true
	}
	return raw != "false"
}

func writeTermActionJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (a *Application) resolveTerminalActionInConversation(ctx context.Context, act *terminal.PendingAction, ok bool, content, status string) bool {
	if act == nil || act.ConversationID == "" || a.Conversation == nil {
		return false
	}
	_, _ = a.Conversation.AppendMessage(ctx, conversation.StoredMessage{
		Conversation: act.ConversationID,
		Role:         "tool",
		ToolName:     actionToolName(act),
		Content:      content,
	})
	preview := content
	if len(preview) > 400 {
		preview = preview[:400] + "..."
	}
	a.Conversation.EmitEvent(act.ConversationID, conversation.StreamEvent{
		Type:     "tool_result",
		Tool:     actionToolName(act),
		OK:       ok,
		Content:  preview,
		Duration: 10,
		Status:   status,
	})
	pending := a.TerminalActions.GetPendingForConversation(domain.UserIDFromContext(ctx), act.ConversationID)
	if len(pending) == 0 {
		a.Conversation.ContinueTurnAsync(ctx, act.ConversationID, act.ExecutionScopeID, act.TaskID)
		return true
	}
	return false
}

func actionToolName(act *terminal.PendingAction) string {
	if act != nil && act.Command == "file.scope" {
		return "file.prepare"
	}
	return "terminal_request"
}

func (a *Application) handleApproveTerminalAction(w http.ResponseWriter, r *http.Request) {
	if a.TerminalActions == nil {
		writeTermActionJSON(w, http.StatusNotFound, map[string]string{"error": "terminal actions unavailable"})
		return
	}
	id := r.PathValue("id")
	var in struct {
		GrantMode       string   `json:"grant_mode"`
		Exclusions      []string `json:"exclusions"`
		AllowedCommands []string `json:"allowed_commands"`
		ResourceRoots   []string `json:"resource_roots"`
		ExpiryMinutes   int      `json:"expiry_minutes"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in)
	}
	act, grant, err := a.TerminalActions.ApproveWithScope(r.Context(), id, terminal.GrantRequest{
		GrantMode: in.GrantMode, Exclusions: in.Exclusions, AllowedCommands: in.AllowedCommands,
		ResourceRoots: in.ResourceRoots, ExpiryMinutes: in.ExpiryMinutes,
	})
	if err != nil {
		writeTermActionJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resMsg := fmt.Sprintf("Action %s approved by user (mode=%s). Executed: %s (exit=%d):\n%s",
		act.ID, func() string {
			if grant != nil {
				return grant.GrantMode
			}
			return "once"
		}(), act.Command+" "+strings.Join(act.Args, " "), act.ExitCode, act.Output)
	if act.Command == "file.scope" && grant != nil {
		resMsg = fmt.Sprintf("User approved the system-generated file scope for this task. The isolated directory was created without shell execution. Operations: %s. Resource: %s.", strings.Join(grant.AllowedCommands, ", "), strings.Join(grant.ResourceRoots, ", "))
	}
	if grant != nil {
		resMsg += fmt.Sprintf("\nGranted scope: %s (ops=%v)", grant.ScopeSummary, grant.AllowedOps)
		if len(grant.Exclusions) > 0 {
			resMsg += fmt.Sprintf(" | Exclusions: %s", strings.Join(grant.Exclusions, ", "))
		}
	}
	continuing := a.resolveTerminalActionInConversation(r.Context(), act, act.ExitCode == 0, resMsg, "completed")
	writeTermActionJSON(w, http.StatusOK, struct {
		*terminal.PendingAction
		Grant      *terminal.PermissionGrant `json:"grant,omitempty"`
		Continuing bool                      `json:"continuing"`
	}{
		PendingAction: act,
		Grant:         grant,
		Continuing:    continuing,
	})
}

func (a *Application) handleRejectTerminalAction(w http.ResponseWriter, r *http.Request) {
	if a.TerminalActions == nil {
		writeTermActionJSON(w, http.StatusNotFound, map[string]string{"error": "terminal actions unavailable"})
		return
	}
	id := r.PathValue("id")
	act, err := a.TerminalActions.Reject(r.Context(), id)
	if err != nil {
		writeTermActionJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	rejMsg := fmt.Sprintf("Action %s (%s) was rejected by user.", act.ID, act.Command+" "+strings.Join(act.Args, " "))
	continuing := a.resolveTerminalActionInConversation(r.Context(), act, false, rejMsg, "error")
	writeTermActionJSON(w, http.StatusOK, struct {
		*terminal.PendingAction
		Continuing bool `json:"continuing"`
	}{
		PendingAction: act,
		Continuing:    continuing,
	})
}

func (a *Application) handleToggleToolGroup(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	group := strings.TrimSpace(r.FormValue("group"))
	if group != "web" && group != "host" {
		http.Error(w, "unsupported tool group", http.StatusBadRequest)
		return
	}
	enabled := r.FormValue("enabled") == "1" || r.FormValue("enabled") == "true"
	val := "false"
	if enabled {
		val = "true"
	}
	_, err := a.Store.DB().ExecContext(r.Context(), `
		INSERT INTO user_settings(user_id, key, value_json, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		u.ID, "tools."+group+"_enabled", val, time.Now().UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"group":   group,
		"enabled": enabled,
	})
}

func (a *Application) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	maxBytes := a.currentConfig().Storage.MaxAttachmentBytes
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		http.Error(w, "invalid upload", http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file field required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	att, err := a.Attachments.Save(r.Context(), r.FormValue("conversation_id"), r.FormValue("project_id"), header.Filename, file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(att)
}

func (a *Application) handleServeAttachment(w http.ResponseWriter, r *http.Request) {
	att, err := a.Attachments.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", att.MimeType)
	if att.Kind != "image" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", att.SafeName))
	}
	http.ServeFile(w, r, att.StoragePath)
}

func (a *Application) handleServeArtifact(w http.ResponseWriter, r *http.Request) {
	if a.ExecRuntime == nil {
		http.NotFound(w, r)
		return
	}
	art, err := a.ExecRuntime.GetArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	artifactsDir := a.currentConfig().Storage.ArtifactsDir
	if absRoot, err := filepath.Abs(artifactsDir); err == nil {
		if realRoot, rErr := filepath.EvalSymlinks(absRoot); rErr == nil {
			absRoot = realRoot
		}
		absPath, pErr := filepath.Abs(art.StoragePath)
		if pErr != nil || !strings.HasPrefix(absPath, absRoot+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", art.MimeType)
	if !art.IsImage || r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", art.SafeName))
	}
	http.ServeFile(w, r, art.StoragePath)
}

func (a *Application) handleExecutionCapabilities(w http.ResponseWriter, r *http.Request) {
	if a.ExecRuntime == nil {
		http.Error(w, "execution runtime unavailable", http.StatusServiceUnavailable)
		return
	}
	report := a.ExecRuntime.ProbeCapabilities(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(report)
}

func (a *Application) handleTranscribe(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(26 << 20); err != nil {
		http.Error(w, "invalid audio form", http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("audio")
	if err != nil {
		http.Error(w, "audio field required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	pid := strings.TrimSpace(r.FormValue("project_id"))
	var hints []string
	if pid != "" {
		if p, pErr := a.Projects.Get(r.Context(), pid); pErr == nil {
			hints = append(hints, p.Name, p.DefaultBranch, p.WorkingBranch)
		}
	}
	normalize := r.FormValue("normalize") != "0"
	pipeline, err := capabilities.Load(r.Context(), a.Store.DB())
	if err != nil {
		http.Error(w, "capability settings unavailable", http.StatusServiceUnavailable)
		return
	}
	if pipeline.LocalOnly {
		role, _, _ := a.Providers.ResolveEffectiveRole(r.Context(), "asr", pid, "", "")
		conn, err := a.Providers.GetConnection(r.Context(), role.ConnectionID)
		if err != nil || conn.Kind != "local" || !security.IsPrivateEndpoint(conn.BaseURL) {
			http.Error(w, "local-only mode requires a local ASR connection", http.StatusForbidden)
			return
		}
		r = r.WithContext(security.LocalOutbound(capabilities.Local(r.Context())))
	}
	asrClient, formatter := a.resolveASRAndFormatter(r.Context(), pid)

	var asrConnID, asrPreset, asrModel string
	if rp, ok, rErr := a.Providers.ResolveEffectiveRole(r.Context(), "asr", pid, "", ""); rErr == nil && ok && rp.ConnectionID != "" {
		asrConnID = rp.ConnectionID
		if c, cErr := a.Providers.GetConnection(r.Context(), rp.ConnectionID); cErr == nil {
			asrPreset = c.ProviderPreset
			asrModel = c.ModelID
		}
		if rp.ModelID != "" {
			asrModel = rp.ModelID
		}
	}
	resID, bRes, bErr := a.Usage.ReserveBudget(r.Context(), asrConnID, "unknown")
	if bErr != nil {
		http.Error(w, bErr.Error(), http.StatusInternalServerError)
		return
	}
	if !bRes.Allowed {
		http.Error(w, "budget exceeded: "+bRes.Reason, http.StatusPaymentRequired)
		return
	}
	start := time.Now()
	callCtx, attempts := a.Usage.TrackProviderRequest(r.Context(), asrConnID, 0)
	tr, err := asrClient.TranscribeWithOptions(callCtx, speech.TranscribeOptions{
		Filename:  header.Filename,
		Audio:     file,
		Language:  r.FormValue("language"),
		Hints:     hints,
		Normalize: normalize,
		Formatter: formatter,
	})
	errCode := ""
	if err != nil {
		errCode = "asr_error"
	}
	a.Usage.CompleteProviderRequest(r.Context(), resID, *attempts, usage.Event{
		ConnectionID:   asrConnID,
		ProviderPreset: asrPreset,
		ModelID:        asrModel,
		RoleName:       "asr",
		ProjectID:      pid,
		RequestCount:   attempts.Count,
		LatencyMS:      time.Since(start).Milliseconds(),
		CostStatus:     "unknown",
		ErrorCode:      errCode,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(tr)
}

func (a *Application) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	isAdmin := u != nil && u.Role == domain.RoleAdmin
	cfgSnap := a.currentConfig()
	homeDir, _ := os.UserHomeDir()
	userReposDir := filepath.Join(cfgSnap.Storage.RepositoriesDir, domain.UserIDFromContext(r.Context()))
	_ = os.MkdirAll(userReposDir, 0o750)

	type rootShortcut struct {
		Label string `json:"label"`
		Path  string `json:"path"`
	}
	var roots []rootShortcut
	seenRoots := map[string]bool{}
	addRoot := func(label, p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if seenRoots[p] {
			return
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			seenRoots[p] = true
			roots = append(roots, rootShortcut{Label: label, Path: p})
		}
	}
	addRoot("Репозитории", userReposDir)
	for _, rPath := range cfgSnap.Execution.AllowedProjectRoots {
		expanded := rPath
		if strings.HasPrefix(expanded, "~/") && homeDir != "" {
			expanded = filepath.Join(homeDir, expanded[2:])
		}
		addRoot(filepath.Base(expanded), expanded)
	}
	if isAdmin && homeDir != "" {
		addRoot("Домашняя (~)", homeDir)
	}

	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		if len(roots) > 0 {
			reqPath = roots[0].Path
		} else {
			reqPath = userReposDir
		}
	}
	if strings.HasPrefix(reqPath, "~/") && homeDir != "" {
		reqPath = filepath.Join(homeDir, reqPath[2:])
	}
	absPath, err := filepath.Abs(filepath.Clean(reqPath))
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	// Non-admin users may only browse inside their userReposDir or configured AllowedProjectRoots.
	if !isAdmin {
		allowed := false
		for _, rt := range roots {
			if absPath == rt.Path || strings.HasPrefix(absPath, rt.Path+string(filepath.Separator)) {
				allowed = true
				break
			}
		}
		if !allowed {
			http.Error(w, "path outside allowed roots", http.StatusForbidden)
			return
		}
	}

	// Block sensitive kernel/system virtual filesystems.
	for _, blocked := range []string{"/proc", "/sys", "/dev"} {
		if absPath == blocked || strings.HasPrefix(absPath, blocked+"/") {
			http.Error(w, "restricted directory", http.StatusForbidden)
			return
		}
	}

	entries, err := os.ReadDir(absPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	showHidden := r.URL.Query().Get("hidden") == "1"
	type dirEntry struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		IsGit bool   `json:"is_git"`
	}
	var dirs []dirEntry
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(absPath, name)
		_, gitErr := os.Stat(filepath.Join(full, ".git"))
		dirs = append(dirs, dirEntry{
			Name:  name,
			Path:  full,
			IsGit: gitErr == nil,
		})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].IsGit != dirs[j].IsGit {
			return dirs[i].IsGit
		}
		return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name)
	})

	parent := filepath.Dir(absPath)
	if parent == absPath {
		parent = ""
	}
	if !isAdmin && parent != "" {
		parentAllowed := false
		for _, rt := range roots {
			if parent == rt.Path || strings.HasPrefix(parent, rt.Path+string(filepath.Separator)) {
				parentAllowed = true
				break
			}
		}
		if !parentAllowed {
			parent = ""
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"current":  absPath,
		"parent":   parent,
		"entries":  dirs,
		"roots":    roots,
		"is_admin": isAdmin,
	})
}

func (a *Application) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	localPath := strings.TrimSpace(r.FormValue("local_path"))
	desc := strings.TrimSpace(r.FormValue("description"))
	rules := strings.TrimSpace(r.FormValue("rules_md"))
	input := projects.RegisterInput{
		Name:         name,
		LocalPath:    localPath,
		Description:  desc,
		RulesMD:      rules,
		InitLocalDir: localPath == "",
	}
	_, err := a.Projects.Register(r.Context(), input)
	if err != nil && errors.Is(err, security.ErrPathTraversal) && localPath != "" {
		if u := domain.UserFromContext(r.Context()); u != nil && u.Role == domain.RoleAdmin {
			if abs, aErr := filepath.Abs(filepath.Clean(localPath)); aErr == nil {
				if st, sErr := os.Stat(abs); sErr == nil && st.IsDir() {
					a.cfgMu.Lock()
					candidate := *a.Config
					already := false
					for _, existing := range candidate.Execution.AllowedProjectRoots {
						if existing == abs {
							already = true
							break
						}
					}
					if !already {
						candidate.Execution.AllowedProjectRoots = append(append([]string(nil), candidate.Execution.AllowedProjectRoots...), abs)
						if saveErr := candidate.SaveRuntimeOverrides(); saveErr == nil {
							a.Config.Execution.AllowedProjectRoots = candidate.Execution.AllowedProjectRoots
							a.Projects.SetAllowedRoots(candidate.Execution.AllowedProjectRoots)
						}
					}
					a.cfgMu.Unlock()
					_, err = a.Projects.Register(r.Context(), input)
				}
			}
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

func (a *Application) handleCreateWorkspaceArea(w http.ResponseWriter, r *http.Request) {
	if _, err := a.Projects.CreateWorkspaceArea(r.Context(), r.FormValue("name")); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

func (a *Application) handleRegisterGitHubProject(w http.ResponseWriter, r *http.Request) {
	ownerRepo := strings.TrimSpace(r.FormValue("owner_repo"))
	if _, err := a.Projects.RegisterFromGitHub(r.Context(), ownerRepo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

func (a *Application) handleSyncProject(w http.ResponseWriter, r *http.Request) {
	_, _, _ = a.Projects.SyncStatus(r.Context(), r.PathValue("id"))
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

func (a *Application) handleUpdateProjectConfig(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	prefAgent := strings.TrimSpace(r.FormValue("preferred_agent"))
	rawChecks := strings.TrimSpace(r.FormValue("checks_json"))
	var defs []projects.CheckDef
	if rawChecks != "" {
		if err := json.Unmarshal([]byte(rawChecks), &defs); err != nil {
			http.Error(w, "invalid checks_json: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := a.Projects.UpdateConfig(r.Context(), id, prefAgent, defs); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

func (a *Application) handleCreateAutomation(w http.ResponseWriter, r *http.Request) {
	if a.Scheduler == nil {
		http.Error(w, "scheduler unavailable", http.StatusServiceUnavailable)
		return
	}
	projectID := strings.TrimSpace(r.FormValue("project_id"))
	if projectID != "" {
		if _, err := a.Projects.Get(r.Context(), projectID); err != nil {
			http.Error(w, "project not found", http.StatusBadRequest)
			return
		}
	}
	kind := strings.TrimSpace(r.FormValue("kind"))
	if _, err := a.Scheduler.Create(r.Context(), projectID, r.FormValue("name"), r.FormValue("schedule_expr"), r.FormValue("prompt"), kind); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}

func (a *Application) handleUpdateAutomation(w http.ResponseWriter, r *http.Request) {
	if a.Scheduler == nil {
		http.Error(w, "scheduler unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := a.Scheduler.Update(r.Context(), r.PathValue("id"), r.FormValue("project_id"), r.FormValue("name"), r.FormValue("schedule_expr"), r.FormValue("prompt"), r.FormValue("kind")); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}

func (a *Application) handleToggleAutomation(w http.ResponseWriter, r *http.Request) {
	if a.Scheduler == nil {
		http.Error(w, "scheduler unavailable", http.StatusServiceUnavailable)
		return
	}
	jobID := r.PathValue("id")
	jobs, err := a.Scheduler.List(r.Context())
	if err != nil {
		http.Error(w, "failed to load automation", http.StatusInternalServerError)
		return
	}
	var enabled bool
	found := false
	for _, job := range jobs {
		if job.ID == jobID {
			enabled = !job.Enabled
			found = true
			break
		}
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if err := a.Scheduler.SetEnabled(r.Context(), jobID, enabled); err != nil {
		http.Error(w, "failed to update automation", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}

func (a *Application) handleDeleteAutomation(w http.ResponseWriter, r *http.Request) {
	if a.Scheduler == nil {
		http.Error(w, "scheduler unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := a.Scheduler.Delete(r.Context(), r.PathValue("id")); err != nil {
		http.Error(w, "failed to delete automation", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/automations", http.StatusSeeOther)
}

func (a *Application) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	splitLines := func(s string) []string {
		var out []string
		for _, line := range strings.Split(s, "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				out = append(out, line)
			}
		}
		return out
	}
	maxCorr := 0
	maxCorrSet := false
	if rawMC := strings.TrimSpace(r.FormValue("max_corrections")); rawMC != "" {
		if v, err := strconv.Atoi(rawMC); err == nil {
			maxCorr = v
			maxCorrSet = true
		}
	}
	t, err := a.Tasks.CreateDraft(r.Context(), tasks.DraftInput{
		ProjectID:          strings.TrimSpace(r.FormValue("project_id")),
		Title:              r.FormValue("title"),
		Description:        r.FormValue("description"),
		Requirements:       splitLines(r.FormValue("requirements")),
		Constraints:        splitLines(r.FormValue("constraints")),
		ForbiddenActions:   splitLines(r.FormValue("forbidden_actions")),
		AcceptanceCriteria: splitLines(r.FormValue("acceptance_criteria")),
		AllowedScope:       splitLines(r.FormValue("allowed_scope")),
		LinkedDecisions:    splitLines(r.FormValue("linked_decisions")),
		AssignedAgent:      strings.TrimSpace(r.FormValue("assigned_agent")),
		MaxCorrections:     maxCorr,
		MaxCorrectionsSet:  maxCorrSet,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, _ = a.Tasks.RequestApproval(r.Context(), t.ID)
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleApproveTask(w http.ResponseWriter, r *http.Request) {
	allowUniso := r.FormValue("allow_unisolated") == "1" || r.FormValue("allow_unisolated") == "on"
	actor := "user"
	if u := domain.UserFromContext(r.Context()); u != nil {
		actor = u.Username
	}
	_, err := a.Tasks.ApproveAndEnqueue(r.Context(), r.PathValue("id"), actor, "approved via UI", allowUniso)
	if err != nil {
		if errors.Is(err, tasks.ErrConcurrentLimitReached) {
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	_ = a.Runner.CancelTask(r.Context(), r.PathValue("id"))
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleReopenTask(w http.ResponseWriter, r *http.Request) {
	_, _ = a.Tasks.Transition(r.Context(), r.PathValue("id"), domain.TaskDraft, "reopened for review")
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleRetryReview(w http.ResponseWriter, r *http.Request) {
	if _, err := a.Runner.RetryReview(r.Context(), r.PathValue("id")); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleSwitchExecutor(w http.ResponseWriter, r *http.Request) {
	_, err := a.Tasks.SwitchExecutor(r.Context(), r.PathValue("id"), r.FormValue("assigned_agent"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handlePublishTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	createPR := r.FormValue("create_pr") == "1" || r.FormValue("create_pr") == "on"
	actor := "user"
	if u := domain.UserFromContext(r.Context()); u != nil {
		actor = u.Username
	}
	_, err := a.Runner.PublishTask(r.Context(), id, actor, r.FormValue("commit_message"), createPR, r.FormValue("pr_title"), r.FormValue("pr_body"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}

func (a *Application) handleTaskDiff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	taskID := r.PathValue("id")
	if _, err := a.Tasks.Get(r.Context(), taskID); err != nil {
		http.NotFound(w, r)
		return
	}
	execs, err := a.Tasks.ListExecutions(r.Context(), taskID)
	if err != nil || len(execs) == 0 || execs[0].DiffPath == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("No diff recorded for this task."))
		return
	}
	data, err := os.ReadFile(execs[0].DiffPath)
	if err != nil {
		http.Error(w, "diff unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(a.Redactor.Redact(string(data))))
}

func (a *Application) handleTaskLog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	taskID := r.PathValue("id")
	if _, err := a.Tasks.Get(r.Context(), taskID); err != nil {
		http.NotFound(w, r)
		return
	}
	execs, err := a.Tasks.ListExecutions(r.Context(), taskID)
	if err != nil || len(execs) == 0 || execs[0].LogPath == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("No log recorded for this task."))
		return
	}
	data, err := os.ReadFile(execs[0].LogPath)
	if err != nil {
		http.Error(w, "log unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(a.Redactor.Redact(string(data))))
}

func (a *Application) handleTaskReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	taskID := r.PathValue("id")
	if _, err := a.Tasks.Get(r.Context(), taskID); err != nil {
		http.NotFound(w, r)
		return
	}
	if a.Reviews == nil {
		http.Error(w, "reviews unavailable", http.StatusNotFound)
		return
	}
	revs, err := a.Reviews.ListByTask(r.Context(), taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(revs)
}

func (a *Application) handleSaveMemory(w http.ResponseWriter, r *http.Request) {
	_, err := a.Memory.Save(r.Context(), memory.SaveInput{
		Scope:        domain.MemoryScope(r.FormValue("scope")),
		ProjectID:    r.FormValue("project_id"),
		Category:     r.FormValue("category"),
		CanonicalKey: r.FormValue("canonical_key"),
		Title:        r.FormValue("title"),
		Content:      r.FormValue("content"),
		Status:       domain.MemoryStatusActive,
		Source:       "user",
		Supersede:    r.FormValue("supersede") == "1" || r.FormValue("supersede") == "on",
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

func (a *Application) handleArchiveAllMemory(w http.ResponseWriter, r *http.Request) {
	if _, err := a.Memory.ArchiveAllActive(r.Context()); err != nil {
		http.Error(w, "failed to archive memory", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

func (a *Application) handleActivateMemory(w http.ResponseWriter, r *http.Request) {
	_, _ = a.Memory.Update(r.Context(), r.PathValue("id"), "", "", "", domain.MemoryStatusActive)
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

func (a *Application) handleArchiveMemory(w http.ResponseWriter, r *http.Request) {
	_ = a.Memory.Archive(r.Context(), r.PathValue("id"))
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

func (a *Application) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	_ = a.Memory.Delete(r.Context(), r.PathValue("id"))
	http.Redirect(w, r, "/memory", http.StatusSeeOther)
}

func (a *Application) handleCheckAgent(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	st, _ := a.Agents.CheckOne(r.Context(), name)
	if uid := domain.UserIDFromContext(r.Context()); uid != "" {
		agents.CheckUserCLIAuth(r.Context(), a.Store, a.currentConfig().Storage.DataDir, uid, name, st.Available)
	}
	http.Redirect(w, r, "/agents", http.StatusSeeOther)
}

func (a *Application) handleRevokeAgentAuth(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if uid := domain.UserIDFromContext(r.Context()); uid != "" {
		agents.RevokeUserCLIAuth(r.Context(), a.Store, a.currentConfig().Storage.DataDir, uid, name)
		a.Store.RecordAudit(r.Context(), "agents", "revoke_cli_auth", uid, "cli_agent", name, "ok", nil)
	}
	http.Redirect(w, r, "/agents", http.StatusSeeOther)
}

func (a *Application) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form: "+err.Error(), http.StatusBadRequest)
		return
	}
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	candidate := *a.Config
	if a.Config.LLM.Vision != nil {
		cp := *a.Config.LLM.Vision
		candidate.LLM.Vision = &cp
	}
	if a.Config.LLM.Memory != nil {
		cp := *a.Config.LLM.Memory
		candidate.LLM.Memory = &cp
	}

	// Timezone (ADR-039): validate before applying anything; empty clears the
	// explicit setting and inherits the host zone. A separate settings form
	// posts only this field — detect it via r.Form so partial posts don't
	// reset unrelated checkbox-backed settings.
	if r.Form.Has("timezone") {
		tzValue := strings.TrimSpace(r.FormValue("timezone"))
		if tzValue != "" {
			if _, err := akestimezone.LoadLocation(tzValue); err != nil {
				http.Error(w, "invalid timezone: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
		candidate.UI.Timezone = tzValue
		candidate.UI.TimezoneSet = tzValue != ""
	}

	if v := strings.TrimSpace(r.FormValue("llm_base_url")); v != "" {
		candidate.LLM.Chat.BaseURL = v
	}
	if v := strings.TrimSpace(r.FormValue("llm_model_id")); v != "" {
		candidate.LLM.Chat.ModelID = v
	}
	if v := strings.TrimSpace(r.FormValue("llm_api_key_env")); v != "" {
		candidate.LLM.Chat.APIKeyEnv = v
	}
	if raw := strings.TrimSpace(r.FormValue("llm_context_limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 2048 {
			http.Error(w, "invalid llm_context_limit: must be an integer >= 2048", http.StatusBadRequest)
			return
		}
		candidate.LLM.Chat.ContextLimit = v
	}
	if raw := strings.TrimSpace(r.FormValue("llm_max_output")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 256 {
			http.Error(w, "invalid llm_max_output: must be an integer >= 256", http.StatusBadRequest)
			return
		}
		candidate.LLM.Chat.MaxOutputTokens = v
	}
	// Partial posts (e.g. the standalone timezone form below this handler's
	// main form) must not clear checkbox-backed settings they never sent:
	// an unchecked checkbox is indistinguishable from an absent field, so
	// only apply a checkbox group when at least one of its fields is present.
	hasAny := func(names ...string) bool {
		for _, n := range names {
			if r.Form.Has(n) {
				return true
			}
		}
		return false
	}
	if hasAny("llm_supports_tools", "llm_supports_vision", "llm_supports_streaming") {
		candidate.LLM.Chat.SupportsTools = r.FormValue("llm_supports_tools") == "on"
		candidate.LLM.Chat.SupportsVision = r.FormValue("llm_supports_vision") == "on"
		candidate.LLM.Chat.SupportsStream = r.FormValue("llm_supports_streaming") == "on"
	}

	if r.Form.Has("asr_enabled") {
		candidate.ASR.Enabled = true
	} else if hasAny("asr_base_url", "asr_model_id", "asr_api_key_env") {
		candidate.ASR.Enabled = false
	}
	if v := strings.TrimSpace(r.FormValue("asr_base_url")); v != "" {
		candidate.ASR.BaseURL = v
	}
	if v := strings.TrimSpace(r.FormValue("asr_model_id")); v != "" {
		candidate.ASR.ModelID = v
	}
	if v := strings.TrimSpace(r.FormValue("asr_api_key_env")); v != "" {
		candidate.ASR.APIKeyEnv = v
	}
	if v := strings.TrimSpace(r.FormValue("github_token_env")); v != "" {
		candidate.GitHub.TokenEnv = v
	}
	if r.Form.Has("github_client_id") {
		candidate.GitHub.ClientID = strings.TrimSpace(r.FormValue("github_client_id"))
	}
	if r.Form.Has("github_device_client_id") {
		candidate.GitHub.DeviceClientID = strings.TrimSpace(r.FormValue("github_device_client_id"))
	}
	if r.Form.Has("github_client_secret_env") {
		candidate.GitHub.ClientSecretEnv = strings.TrimSpace(r.FormValue("github_client_secret_env"))
	}
	if r.Form.Has("github_oauth_base_url") {
		candidate.GitHub.OAuthBaseURL = strings.TrimSpace(r.FormValue("github_oauth_base_url"))
	}
	if v := strings.TrimSpace(r.FormValue("sandbox_mode")); v != "" {
		candidate.Execution.SandboxMode = v
	}
	if r.Form.Has("allowed_project_roots") {
		var roots []string
		for _, p := range strings.Split(r.FormValue("allowed_project_roots"), ",") {
			if p = strings.TrimSpace(p); p != "" {
				roots = append(roots, p)
			}
		}
		candidate.Execution.AllowedProjectRoots = roots
	}
	if v := strings.TrimSpace(r.FormValue("default_executor")); v != "" {
		candidate.Execution.DefaultExecutor = v
	}
	if r.Form.Has("policy_mode") {
		candidate.Policy.Mode = strings.ToLower(strings.TrimSpace(r.FormValue("policy_mode")))
	}
	if r.Form.Has("policy_trusted_roots") {
		candidate.Policy.TrustedRoots = splitComma(r.FormValue("policy_trusted_roots"))
	}
	if r.Form.Has("policy_denied_roots") {
		candidate.Policy.DeniedRoots = splitComma(r.FormValue("policy_denied_roots"))
	}
	if hasAny("policy_allow_unrestricted", "policy_mode", "policy_trusted_roots", "policy_denied_roots") {
		allowUnrestricted := r.FormValue("policy_allow_unrestricted") == "on"
		candidate.Policy.AllowUnrestricted = &allowUnrestricted
	}
	if r.Form.Has("allow_unisolated") {
		candidate.Execution.AllowUnisolated = true
	} else if hasAny("llm_base_url", "sandbox_mode", "default_executor", "allowed_project_roots") {
		candidate.Execution.AllowUnisolated = false
	}
	if r.Form.Has("allow_network_in_sandbox") {
		candidate.Execution.AllowNetworkInSandbox = true
	} else if hasAny("llm_base_url", "sandbox_mode", "default_executor", "allowed_project_roots") {
		candidate.Execution.AllowNetworkInSandbox = false
	}
	if userCnt, uErr := a.Users.Count(r.Context()); uErr == nil && userCnt > 1 {
		if candidate.Execution.AllowUnisolated || strings.EqualFold(candidate.Execution.SandboxMode, "none") {
			http.Error(w, "disabling execution sandbox via web UI is forbidden in multi-user mode", http.StatusForbidden)
			return
		}
	}
	if raw := strings.TrimSpace(r.FormValue("max_llm_calls_per_task")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			http.Error(w, "invalid max_llm_calls_per_task: must be >= 0 (0 uses the default)", http.StatusBadRequest)
			return
		}
		candidate.Execution.MaxLLMCallsPerTask = v
	}
	if raw := strings.TrimSpace(r.FormValue("max_tokens_per_task")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			http.Error(w, "invalid max_tokens_per_task: must be >= 0 (0 uses the default)", http.StatusBadRequest)
			return
		}
		candidate.Execution.MaxTokensPerTask = v
	}
	if raw := strings.TrimSpace(r.FormValue("loop_timeout_seconds")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 60 || v > 3600 {
			http.Error(w, "invalid loop_timeout_seconds: must be between 60 and 3600", http.StatusBadRequest)
			return
		}
		candidate.Execution.LoopTimeoutSeconds = v
	}
	if vm := strings.TrimSpace(r.FormValue("vision_model_id")); vm != "" {
		if candidate.LLM.Vision == nil {
			cp := candidate.LLM.Chat
			cp.Name = "vision"
			cp.SupportsVision = true
			candidate.LLM.Vision = &cp
		}
		candidate.LLM.Vision.ModelID = vm
		candidate.LLM.Vision.SupportsVision = true
	}
	if mm := strings.TrimSpace(r.FormValue("memory_model_id")); mm != "" {
		if candidate.LLM.Memory == nil {
			cp := candidate.LLM.Chat
			cp.Name = "memory"
			candidate.LLM.Memory = &cp
		}
		candidate.LLM.Memory.ModelID = mm
	}

	if err := candidate.Validate(); err != nil {
		http.Error(w, "invalid settings: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := candidate.SaveRuntimeOverrides(); err != nil {
		http.Error(w, "failed to save settings: "+err.Error(), http.StatusInternalServerError)
		return
	}

	previousTimezone := ""
	if a.Config != nil {
		previousTimezone = a.Config.UI.Timezone
	}
	*a.Config = candidate
	if a.Scheduler != nil && r.Form.Has("timezone") && candidate.UI.Timezone != previousTimezone {
		if loc, lErr := akestimezone.LoadLocation(candidate.UI.Timezone); lErr == nil {
			if _, recErr := a.Scheduler.RecalculateNextRuns(r.Context(), loc); recErr != nil && a.Logger != nil {
				a.Logger.Error(r.Context(), "recalculate schedules after timezone change", "error", recErr.Error())
			}
		} else if a.Logger != nil {
			a.Logger.Error(r.Context(), "load timezone after settings save", "error", lErr.Error())
		}
	}
	a.Projects.SetAllowedRoots(a.Config.Execution.AllowedProjectRoots)
	if a.Policy != nil {
		a.Policy = policy.NewService(policy.Config{
			Mode:              policy.Mode(a.Config.Policy.EffectiveMode()),
			TrustedRoots:      append(append([]string{}, a.Config.Policy.TrustedRoots...), a.Config.Execution.AllowedProjectRoots...),
			DeniedRoots:       a.Config.Policy.DeniedRoots,
			AllowUnrestricted: a.Config.Policy.AllowUnrestricted,
		}, a.Policy.Store())
	}
	a.Conversation.SetLoopTimeout(a.Config.Execution.LoopTimeoutSeconds)
	a.LLM.Reload(a.Config.LLM)
	a.ASR = speech.NewOpenAIASR(a.Config.ASR, a.Redactor)
	a.GitHub = github.NewClient(a.Config.GitHub, a.Redactor)
	// Re-derive trusted git token hosts from the freshly saved config (GHES hot-reload).
	ghTrustedHosts := make([]string, 0, 2)
	if h := github.APIHostFromBaseURL(a.Config.GitHub.APIBaseURL); h != "" && h != "api.github.com" {
		ghTrustedHosts = append(ghTrustedHosts, h)
	}
	if h := github.APIHostFromBaseURL(a.Config.GitHub.OAuthBaseURL); h != "" && h != "github.com" {
		ghTrustedHosts = append(ghTrustedHosts, h)
	}
	a.Git.SetTrustedTokenHosts(ghTrustedHosts)
	a.Runner.SetGitHubClient(a.GitHub)
	a.Redactor.AddSecrets(a.Config.KnownSecrets()...)
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=saved"), http.StatusSeeOther)
}

// splitComma splits a comma-separated form value into trimmed non-empty entries.
func splitComma(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func resolveRequestLang(ctx context.Context, r *http.Request, defaultLang string) domain.Language {
	if r != nil {
		if c, err := r.Cookie("akes_lang"); err == nil {
			if c.Value == string(domain.LangEN) {
				return domain.LangEN
			}
			if c.Value == string(domain.LangRU) {
				return domain.LangRU
			}
		}
	}
	if u := domain.UserFromContext(ctx); u != nil {
		if u.Language == string(domain.LangEN) {
			return domain.LangEN
		}
		if u.Language == string(domain.LangRU) {
			return domain.LangRU
		}
	}
	if r != nil {
		if u := domain.UserFromContext(r.Context()); u != nil {
			if u.Language == string(domain.LangEN) {
				return domain.LangEN
			}
			if u.Language == string(domain.LangRU) {
				return domain.LangRU
			}
		}
	}
	if defaultLang == string(domain.LangEN) {
		return domain.LangEN
	}
	return domain.LangRU
}
