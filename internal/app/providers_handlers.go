package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/speech"
	"github.com/AVP-Dev/akes/internal/usage"
)

func (a *Application) mountProviderRoutes(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /providers", authWrap(a.handleCreateProvider))
	mux.HandleFunc("POST /providers/{id}/update", authWrap(a.handleUpdateProvider))
	mux.HandleFunc("POST /providers/{id}/check", authWrap(a.handleCheckProvider))
	mux.HandleFunc("GET /api/providers/{id}/models", authWrap(a.handleListProviderModels))
	mux.HandleFunc("POST /providers/{id}/toggle", authWrap(a.handleToggleProvider))
	mux.HandleFunc("POST /providers/{id}/rotate", authWrap(a.handleRotateProvider))
	mux.HandleFunc("POST /providers/{id}/delete", authWrap(a.handleDeleteProvider))
	mux.HandleFunc("POST /settings/roles", authWrap(a.handleSaveRoleProfile))
	mux.HandleFunc("POST /settings/budget", authWrap(a.handleSaveBudget))
	mux.HandleFunc("POST /conversations/{id}/model", authWrap(a.handleSwitchConversationModel))
	mux.HandleFunc("POST /conversations/{id}/executor", authWrap(a.handleSwitchConversationExecutor))
	mux.HandleFunc("POST /onboarding/skip", authWrap(a.handleSkipOnboarding))
}

func (a *Application) handleCreateProvider(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.FormValue("kind"))
	if kind == "" {
		kind = "cloud_api"
	}
	preset := strings.TrimSpace(r.FormValue("provider_preset"))
	name := strings.TrimSpace(r.FormValue("name"))
	modelID := strings.TrimSpace(r.FormValue("model_id"))
	baseURL := strings.TrimSpace(r.FormValue("base_url"))
	if preset != "" {
		if p, ok := providers.FindPreset(preset); ok {
			if baseURL == "" {
				baseURL = p.DefaultBaseURL
			}
			if name == "" {
				name = p.DisplayName
			}
		}
	}
	if name == "" {
		name = "Provider"
	}
	ctxLim, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("context_limit")))
	maxOut, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_output_tokens")))
	timeoutSec, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("timeout_seconds")))
	allowPriv := r.FormValue("allow_private_network") == "on" || r.FormValue("allow_private_network") == "1" || kind == "local"
	if allowPriv {
		allowed := a.currentConfig().Execution.AllowedLocalEndpoints
		if !security.IsAllowedLocalEndpoint(baseURL, allowed) {
			http.Error(w, "local/private endpoint is not permitted by admin network policy", http.StatusForbidden)
			return
		}
	}
	isPaid := r.FormValue("is_paid") == "on" || r.FormValue("is_paid") == "1"

	conn, err := a.Providers.CreateConnection(r.Context(), providers.CreateConnectionInput{
		Name:                name,
		Kind:                kind,
		ProviderPreset:      preset,
		BaseURL:             baseURL,
		ModelID:             modelID,
		APIKeyEnv:           r.FormValue("api_key_env"),
		SecretValue:         r.FormValue("api_key"),
		TimeoutSeconds:      timeoutSec,
		ContextLimit:        ctxLim,
		MaxOutputTokens:     maxOut,
		IsPaid:              isPaid,
		AllowPrivateNetwork: allowPriv,
	})
	if err != nil {
		http.Error(w, "failed to create provider connection: "+err.Error(), http.StatusBadRequest)
		return
	}
	if baseURL != "" && (strings.TrimSpace(r.FormValue("api_key")) != "" || strings.TrimSpace(r.FormValue("api_key_env")) != "" || kind == "local") {
		if checked, models, checkErr := a.Providers.CheckConnection(r.Context(), conn.ID); checkErr == nil {
			conn = checked
			a.cacheProviderModels(conn.ID, models)
			if conn.ModelID == "" && len(models) > 0 {
				picked := pickPreferredChatModel(models)
				if upd, uErr := a.Providers.UpdateConnection(r.Context(), conn.ID, providers.UpdateConnectionInput{
					Name:    conn.Name,
					BaseURL: conn.BaseURL,
					ModelID: picked,
				}); uErr == nil {
					conn = upd
				}
			}
		}
	}
	if r.FormValue("make_default") == "1" || r.FormValue("make_default") == "on" {
		_ = a.Providers.SetRoleProfile(r.Context(), "user", "", "conversation", conn.ID, conn.ModelID, "")
	}
	next := strings.TrimSpace(r.FormValue("next"))
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		next = "/settings?notice=provider_created"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Application) handleUpdateProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cur, err := a.Providers.GetConnection(r.Context(), id)
	if err != nil {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	baseURL := strings.TrimSpace(r.FormValue("base_url"))
	if baseURL == "" {
		baseURL = cur.BaseURL
	}
	allowPriv := r.FormValue("allow_private_network") == "on" || r.FormValue("allow_private_network") == "1" || cur.Kind == "local"
	if allowPriv {
		allowed := a.currentConfig().Execution.AllowedLocalEndpoints
		if !security.IsAllowedLocalEndpoint(baseURL, allowed) {
			http.Error(w, "local/private endpoint is not permitted by admin network policy", http.StatusForbidden)
			return
		}
	}
	ctxLim, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("context_limit")))
	maxOut, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_output_tokens")))
	timeoutSec, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("timeout_seconds")))
	isPaid := r.FormValue("is_paid") == "on" || r.FormValue("is_paid") == "1"
	caps := cur.Capabilities
	if r.FormValue("cap_tools") != "" {
		caps.Tools = providers.CapState(r.FormValue("cap_tools"))
	}
	if r.FormValue("cap_vision") != "" {
		caps.Vision = providers.CapState(r.FormValue("cap_vision"))
	}
	if r.FormValue("cap_streaming") != "" {
		caps.Streaming = providers.CapState(r.FormValue("cap_streaming"))
	}
	updated, err := a.Providers.UpdateConnection(r.Context(), id, providers.UpdateConnectionInput{
		Name:                r.FormValue("name"),
		BaseURL:             baseURL,
		ModelID:             r.FormValue("model_id"),
		AuthMode:            r.FormValue("auth_mode"),
		TimeoutSeconds:      timeoutSec,
		ContextLimit:        ctxLim,
		MaxOutputTokens:     maxOut,
		IsPaid:              isPaid,
		AllowPrivateNetwork: allowPriv,
		Capabilities:        &caps,
	})
	if err != nil {
		http.Error(w, "failed to update provider connection: "+err.Error(), http.StatusBadRequest)
		return
	}
	a.syncModelSelection(r.Context(), updated.ID, updated.ModelID)
	http.Redirect(w, r, "/settings?notice=provider_updated", http.StatusSeeOther)
}

// syncModelSelection keeps the user's default conversation role and existing conversation overrides
// aligned when a provider's model is updated in Settings, preventing stale model mismatches in Chat.
func (a *Application) syncModelSelection(ctx context.Context, connID, modelID string) {
	if connID == "" || modelID == "" {
		return
	}
	if rp, ok, _ := a.Providers.ResolveEffectiveRole(ctx, "conversation", "", "", ""); !ok || rp.ConnectionID == "" || rp.ConnectionID == connID {
		_ = a.Providers.SetRoleProfile(ctx, "user", "", "conversation", connID, modelID, "")
	}
	if roles, err := a.Providers.ListRoleProfiles(ctx); err == nil {
		for _, rp := range roles {
			if rp.RoleName == "conversation" && rp.ScopeType == "conversation" && rp.ConnectionID == connID && rp.ModelID != modelID {
				_ = a.Providers.SetRoleProfile(ctx, "conversation", rp.ScopeID, "conversation", connID, modelID, "")
			}
		}
	}
}

func (a *Application) handleCheckProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, _, err := a.Providers.CheckConnection(r.Context(), id)
	if err != nil {
		http.Redirect(w, r, "/settings?notice=provider_check_failed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings?notice=provider_checked", http.StatusSeeOther)
}

func (a *Application) handleListProviderModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, models, err := a.Providers.CheckConnection(r.Context(), id)
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	} else {
		a.cacheProviderModels(id, models)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"models":  models,
		"current": conn.ModelID,
		"status":  conn.Status,
		"error":   errMsg,
	})
}

func (a *Application) cacheProviderModels(connID string, models []string) {
	if connID == "" || len(models) == 0 {
		return
	}
	cp := make([]string, len(models))
	copy(cp, models)
	a.modelsMu.Lock()
	if a.modelsCache == nil {
		a.modelsCache = make(map[string][]string)
	}
	a.modelsCache[connID] = cp
	a.modelsMu.Unlock()
}

func (a *Application) cachedProviderModels(connID string) []string {
	if connID == "" {
		return nil
	}
	a.modelsMu.RLock()
	defer a.modelsMu.RUnlock()
	if a.modelsCache == nil {
		return nil
	}
	src := a.modelsCache[connID]
	if len(src) == 0 {
		return nil
	}
	cp := make([]string, len(src))
	copy(cp, src)
	return cp
}

func pickPreferredChatModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	skipSub := []string{"embed", "rerank", "starcoder", "whisper", "tts", "guard", "reward", "parse", "bge-", "e5-"}
	preferSub := []string{"llama-3.3", "llama-3.1", "gpt-4o", "deepseek", "qwen", "claude", "mistral", "gemma"}
	isSkipped := func(m string) bool {
		lm := strings.ToLower(m)
		for _, s := range skipSub {
			if strings.Contains(lm, s) {
				return true
			}
		}
		return false
	}
	for _, pref := range preferSub {
		for _, m := range models {
			if !isSkipped(m) && strings.Contains(strings.ToLower(m), pref) {
				return m
			}
		}
	}
	for _, m := range models {
		if !isSkipped(m) {
			return m
		}
	}
	return models[0]
}

func (a *Application) handleToggleProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, err := a.Providers.GetConnection(r.Context(), id)
	if err != nil {
		http.Error(w, "connection not found", http.StatusNotFound)
		return
	}
	if err := a.Providers.SetEnabled(r.Context(), id, !conn.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/settings?notice=provider_updated", http.StatusSeeOther)
}

func (a *Application) handleRotateProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.Providers.RotateCredential(r.Context(), id, r.FormValue("api_key_env"), r.FormValue("api_key")); err != nil {
		http.Error(w, "failed to rotate credential: "+err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/settings?notice=credential_rotated", http.StatusSeeOther)
}

func (a *Application) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := a.Providers.DeleteConnection(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/settings?notice=provider_deleted", http.StatusSeeOther)
}

func (a *Application) handleSaveRoleProfile(w http.ResponseWriter, r *http.Request) {
	roleName := strings.TrimSpace(r.FormValue("role_name"))
	scopeType := strings.TrimSpace(r.FormValue("scope_type"))
	if scopeType == "" {
		scopeType = "user"
	}
	scopeID := strings.TrimSpace(r.FormValue("scope_id"))
	connID := strings.TrimSpace(r.FormValue("connection_id"))
	modelID := strings.TrimSpace(r.FormValue("model_id"))
	execName := strings.TrimSpace(r.FormValue("executor_name"))

	if connID != "" && modelID == "" {
		if c, err := a.Providers.GetConnection(r.Context(), connID); err == nil {
			modelID = c.ModelID
		}
	}
	if err := a.Providers.SetRoleProfile(r.Context(), scopeType, scopeID, roleName, connID, modelID, execName); err != nil {
		http.Error(w, "failed to save role profile: "+err.Error(), http.StatusBadRequest)
		return
	}
	next := strings.TrimSpace(r.FormValue("next"))
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		next = "/settings?notice=role_saved"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Application) handleSwitchConversationModel(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if _, err := a.Conversation.GetConversation(r.Context(), convID); err != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	mode := strings.TrimSpace(r.FormValue("mode"))
	connID := strings.TrimSpace(r.FormValue("connection_id"))
	modelID := strings.TrimSpace(r.FormValue("model_id"))
	if connID != "" && modelID == "" {
		if c, err := a.Providers.GetConnection(r.Context(), connID); err == nil {
			modelID = c.ModelID
		}
	}

	switch mode {
	case "default":
		_ = a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "conversation", "", "", "")
	case "conv_only":
		if err := a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "conversation", connID, modelID, ""); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		if err := a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "conversation", connID, modelID, ""); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if connID != "" {
			_ = a.Providers.SetRoleProfile(r.Context(), "user", "", "conversation", connID, modelID, "")
			if modelID != "" {
				_, _ = a.Providers.UpdateConnection(r.Context(), connID, providers.UpdateConnectionInput{ModelID: modelID})
			}
		}
	}
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"connection_id": connID,
			"model_id":      modelID,
		})
		return
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handleSwitchConversationExecutor(w http.ResponseWriter, r *http.Request) {
	convID := r.PathValue("id")
	if _, err := a.Conversation.GetConversation(r.Context(), convID); err != nil {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	mode := strings.TrimSpace(r.FormValue("mode"))
	execName := strings.TrimSpace(r.FormValue("executor_name"))

	switch mode {
	case "default":
		_ = a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "executor", "", "", "")
	case "make_default":
		if execName != "" {
			_ = a.Providers.SetRoleProfile(r.Context(), "user", "", "executor", "", "", execName)
			_ = a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "executor", "", "", execName)
		}
	default:
		if err := a.Providers.SetRoleProfile(r.Context(), "conversation", convID, "executor", "", "", execName); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	http.Redirect(w, r, "/?conv="+convID, http.StatusSeeOther)
}

func (a *Application) handleSkipOnboarding(w http.ResponseWriter, r *http.Request) {
	u := domain.UserFromContext(r.Context())
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	val, _ := json.Marshal(true)
	_, _ = a.Store.DB().ExecContext(r.Context(), `
		INSERT INTO user_settings(user_id, key, value_json, updated_at)
		VALUES (?, 'onboarding.skipped', ?, ?)
		ON CONFLICT(user_id, key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		u.ID, string(val), time.Now().UTC().Format(time.RFC3339Nano),
	)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Application) isOnboardingSkipped(ctx context.Context, userID string) bool {
	var raw string
	err := a.Store.DB().QueryRowContext(ctx, `SELECT value_json FROM user_settings WHERE user_id = ? AND key = 'onboarding.skipped'`, userID).Scan(&raw)
	return err == nil && raw == "true"
}

// ResolveRoleSnapshot resolves an immutable llm.ResolvedProvider for the given role using Task -> Chat -> Project -> User defaults.
// Non-ASR roles (supervisor, writer, critic, memory, vision, text_norm) inherit the user's conversation profile if not explicitly overridden.
func (a *Application) ResolveRoleSnapshot(ctx context.Context, target llm.RoleTarget) (llm.ResolvedProvider, error) {
	rp, ok, err := a.Providers.ResolveEffectiveRole(ctx, target.Role, target.ProjectID, target.ConversationID, target.TaskID)
	if err != nil {
		return llm.ResolvedProvider{}, err
	}
	if (!ok || rp.ConnectionID == "") && target.Role != "conversation" && target.Role != "asr" && target.Role != "executor" {
		rp, ok, err = a.Providers.ResolveEffectiveRole(ctx, "conversation", target.ProjectID, target.ConversationID, target.TaskID)
		if err != nil {
			return llm.ResolvedProvider{}, err
		}
	}
	if !ok || rp.ConnectionID == "" {
		return llm.ResolvedProvider{}, errors.New("provider not configured for role " + target.Role + "; configure a connection in Settings")
	}
	conn, err := a.Providers.GetConnection(ctx, rp.ConnectionID)
	if err != nil {
		return llm.ResolvedProvider{}, err
	}
	if !conn.Enabled {
		return llm.ResolvedProvider{}, errors.New("provider connection is disabled: " + conn.Name)
	}
	cfgSnap := a.currentConfig()
	if conn.AllowPrivateNetwork || conn.Kind == "local" {
		if !security.IsAllowedLocalEndpoint(conn.BaseURL, cfgSnap.Execution.AllowedLocalEndpoints) {
			return llm.ResolvedProvider{}, errors.New("local/private endpoint is not permitted by admin network policy")
		}
	}
	if target.Role == "vision" && conn.Capabilities.Vision == providers.CapUnsupported {
		return llm.ResolvedProvider{}, llm.ErrVisionUnsupported
	}
	apiKey, err := a.Providers.ResolveAPIKey(ctx, conn)
	if err != nil && conn.AuthMode != "none" {
		return llm.ResolvedProvider{}, err
	}
	modelID := rp.ModelID
	if modelID == "" {
		modelID = conn.ModelID
	}
	prof := config.LLMProfile{
		Name:                  conn.Name,
		Provider:              conn.Protocol,
		BaseURL:               conn.BaseURL,
		APIKey:                apiKey,
		ModelID:               modelID,
		ContextLimit:          conn.ContextLimit,
		MaxOutputTokens:       conn.MaxOutputTokens,
		Temperature:           conn.Temperature,
		UseTemperature:        conn.UseTemperature,
		TimeoutSeconds:        conn.TimeoutSeconds,
		SupportsTools:         conn.Capabilities.Tools != providers.CapUnsupported,
		SupportsVision:        conn.Capabilities.Vision != providers.CapUnsupported,
		SupportsStream:        conn.Capabilities.Streaming != providers.CapUnsupported,
		IsPaid:                conn.IsPaid,
		AllowPrivateNetwork:   conn.AllowPrivateNetwork,
		EnforceLocalAllowlist: true,
		AllowedLocalEndpoints: cfgSnap.Execution.AllowedLocalEndpoints,
	}
	return llm.ResolvedProvider{
		Provider:       llm.NewOpenAIClient(prof, a.Redactor),
		ConnectionID:   conn.ID,
		ProviderPreset: conn.ProviderPreset,
		ModelID:        modelID,
		IsPaid:         conn.IsPaid,
		CostStatus:     "unknown",
	}, nil
}

// ResolveRoleClient resolves an llm.Provider for the given role using Task -> Chat -> Project -> User defaults.
func (a *Application) ResolveRoleClient(ctx context.Context, roleName, projectID, convID, taskID string) (llm.Provider, providers.Connection, error) {
	res, err := a.ResolveRoleSnapshot(ctx, llm.RoleTarget{
		Role:           roleName,
		ProjectID:      projectID,
		ConversationID: convID,
		TaskID:         taskID,
	})
	if err != nil {
		return nil, providers.Connection{}, err
	}
	conn, _ := a.Providers.GetConnection(ctx, res.ConnectionID)
	return res.Provider, conn, nil
}

func (a *Application) resolveASRAndFormatter(ctx context.Context, projectID string) (*speech.OpenAIASR, llm.Provider) {
	asrClient := speech.NewOpenAIASR(config.ASRConfig{Enabled: false}, a.Redactor)
	if domain.UserIDFromContext(ctx) == "" {
		return asrClient, nil
	}
	if rp, ok, err := a.Providers.ResolveEffectiveRole(ctx, "asr", projectID, "", ""); err == nil && ok && rp.ConnectionID != "" {
		if conn, cErr := a.Providers.GetConnection(ctx, rp.ConnectionID); cErr == nil && conn.Enabled {
			cfgSnap := a.currentConfig()
			if (!conn.AllowPrivateNetwork && conn.Kind != "local") || security.IsAllowedLocalEndpoint(conn.BaseURL, cfgSnap.Execution.AllowedLocalEndpoints) {
				if apiKey, kErr := a.Providers.ResolveAPIKey(ctx, conn); kErr == nil || conn.AuthMode == "none" {
					modelID := rp.ModelID
					if modelID == "" {
						modelID = conn.ModelID
					}
					asrClient = speech.NewOpenAIASR(config.ASRConfig{
						Enabled:               true,
						Provider:              conn.Protocol,
						BaseURL:               conn.BaseURL,
						APIKey:                apiKey,
						ModelID:               modelID,
						TimeoutSeconds:        conn.TimeoutSeconds,
						AllowPrivateNetwork:   conn.AllowPrivateNetwork,
						EnforceLocalAllowlist: true,
						AllowedLocalEndpoints: cfgSnap.Execution.AllowedLocalEndpoints,
					}, a.Redactor)
				}
			}
		}
	}
	var formatter llm.Provider
	if fRes, err := a.ResolveRoleSnapshot(ctx, llm.RoleTarget{Role: "text_norm", ProjectID: projectID}); err == nil && fRes.Provider != nil {
		formatter = fRes.Provider
	}
	return asrClient, formatter
}

type usageHookAdapter struct {
	store *usage.Store
}

func (u usageHookAdapter) CheckAndReserve(ctx context.Context, connectionID, costStatus string, estTokens int, estCostUSD float64) (string, bool, string, error) {
	resID, res, err := u.store.ReserveBudgetWithEstimate(ctx, connectionID, costStatus, estTokens, estCostUSD)
	return resID, res.Allowed, res.Reason, err
}

func (u usageHookAdapter) RecordAndRelease(ctx context.Context, reservationID string, rec llm.UsageRecord) {
	_ = u.store.CommitReservation(ctx, reservationID, usage.Event{
		UserID:          rec.UserID,
		ConnectionID:    rec.ConnectionID,
		ProviderPreset:  rec.ProviderPreset,
		ModelID:         rec.ModelID,
		RoleName:        rec.RoleName,
		ProjectID:       rec.ProjectID,
		TaskID:          rec.TaskID,
		RequestCount:    1,
		InputTokens:     rec.InputTokens,
		OutputTokens:    rec.OutputTokens,
		CachedTokens:    rec.CachedTokens,
		ReasoningTokens: rec.ReasoningTokens,
		LatencyMS:       rec.LatencyMS,
		CostStatus:      rec.CostStatus,
		ErrorCode:       rec.ErrorCode,
		RateLimited:     rec.RateLimited,
	})
}

func (a *Application) handleSaveBudget(w http.ResponseWriter, r *http.Request) {
	maxReq, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_requests")))
	maxTok, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_tokens")))
	maxCost, _ := strconv.ParseFloat(strings.TrimSpace(r.FormValue("max_cost_usd")), 64)
	softPct, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("soft_warn_pct")))
	blockUnknown := r.FormValue("block_unknown_cost") == "1" || r.FormValue("block_unknown_cost") == "on"

	if err := a.Usage.SetBudget(r.Context(), usage.Budget{
		ConnectionID:     strings.TrimSpace(r.FormValue("connection_id")),
		MaxRequests:      maxReq,
		MaxTokens:        maxTok,
		MaxCostUSD:       maxCost,
		SoftWarnPct:      softPct,
		BlockUnknownCost: blockUnknown,
	}); err != nil {
		http.Error(w, "failed to save budget: "+err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/settings?notice=budget_saved", http.StatusSeeOther)
}
