package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/providerhttp"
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
	mux.HandleFunc("POST /settings/capabilities", authWrap(a.handlePipelineSettings))
	mux.HandleFunc("POST /conversations/{id}/pipeline", authWrap(a.handleConversationPipeline))
	mux.HandleFunc("POST /settings/roles", authWrap(a.handleSaveRoleProfile))
	mux.HandleFunc("POST /settings/budget", authWrap(a.handleSaveBudget))
	mux.HandleFunc("POST /settings/rules", authWrap(a.handleSaveUserRules))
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
	explicitName := strings.TrimSpace(r.FormValue("name"))
	modelID := strings.TrimSpace(r.FormValue("model_id"))
	baseURL := strings.TrimSpace(r.FormValue("base_url"))
	presetDisplayName := ""
	if preset != "" {
		if p, ok := providers.FindPreset(preset); ok {
			if baseURL == "" {
				baseURL = p.DefaultBaseURL
			}
			presetDisplayName = p.DisplayName
		}
	}
	name := a.resolveProviderConnectionName(r.Context(), explicitName, preset, presetDisplayName, baseURL)
	ctxLim, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("context_limit")))
	maxOut, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_output_tokens")))
	timeoutSec, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("timeout_seconds")))
	temperature, useTemperature, _, err := parseTemperatureSettings(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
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
		Temperature:         temperature,
		UseTemperature:      useTemperature,
		IsPaid:              isPaid,
		AllowPrivateNetwork: allowPriv,
	})
	if err != nil {
		if errors.Is(err, providers.ErrConnectionExists) {
			http.Redirect(w, r, "/settings?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Error(w, "failed to create provider connection: "+err.Error(), http.StatusBadRequest)
		return
	}
	if baseURL != "" && (strings.TrimSpace(r.FormValue("api_key")) != "" || strings.TrimSpace(r.FormValue("api_key_env")) != "" || kind == "local") {
		if checked, catalog, checkErr := a.Providers.CheckConnectionCatalog(r.Context(), conn.ID); checkErr == nil {
			conn = checked
			a.cacheProviderCatalog(conn.ID, catalog)
			models := modelIDsFromCatalog(catalog)
			if (r.FormValue("make_default") == "1" || r.FormValue("make_default") == "on") && conn.ModelID == "" {
				picked := pickPreferredChatModel(a.chatModelOptions(r.Context(), conn, models, ""))
				if upd, uErr := a.Providers.UpdateConnection(r.Context(), conn.ID, providers.UpdateConnectionInput{
					Name:    conn.Name,
					BaseURL: conn.BaseURL,
					ModelID: picked,
				}); uErr == nil {
					conn = upd
				}
			}
			if ctxLim <= 0 {
				if eff := a.Providers.EffectiveContextLimit(r.Context(), conn, conn.ModelID); eff > 0 && eff != conn.ContextLimit {
					if upd, uErr := a.Providers.UpdateConnection(r.Context(), conn.ID, providers.UpdateConnectionInput{
						Name:         conn.Name,
						BaseURL:      conn.BaseURL,
						ModelID:      conn.ModelID,
						ContextLimit: eff,
					}); uErr == nil {
						conn = upd
					}
				}
			}
		}
	}
	if r.FormValue("make_default") == "1" || r.FormValue("make_default") == "on" {
		_ = a.Providers.SetRoleProfile(r.Context(), "user", "", "conversation", conn.ID, conn.ModelID, "")
	}
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=provider_created"), http.StatusSeeOther)
}

func safeInternalRedirect(raw, fallback string) string {
	next := strings.TrimSpace(raw)
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\r\n\\") {
		return fallback
	}
	return next
}

func (a *Application) resolveProviderConnectionName(ctx context.Context, explicitName, presetID, presetDisplayName, baseURL string) string {
	baseName := explicitName
	autoGenerated := explicitName == ""
	if autoGenerated {
		if (presetID == "" || presetID == "custom" || presetID == "custom_local") && baseURL != "" {
			if u, err := url.Parse(baseURL); err == nil && u.Hostname() != "" {
				baseName = u.Hostname()
			}
		}
		if baseName == "" {
			baseName = presetDisplayName
		}
		if baseName == "" {
			baseName = "Provider"
		}
	} else if presetDisplayName != "" && strings.EqualFold(explicitName, presetDisplayName) {
		// Onboarding wizard auto-fills wiz-name with the preset display name; disambiguate if reused.
		autoGenerated = true
	}
	if !autoGenerated {
		return baseName
	}
	existing, err := a.Providers.ListConnections(ctx)
	if err != nil || len(existing) == 0 {
		return baseName
	}
	taken := make(map[string]bool, len(existing))
	for _, c := range existing {
		taken[strings.ToLower(strings.TrimSpace(c.Name))] = true
	}
	if !taken[strings.ToLower(baseName)] {
		return baseName
	}
	for n := 2; n < 1000; n++ {
		candidate := fmt.Sprintf("%s (%d)", baseName, n)
		if !taken[strings.ToLower(candidate)] {
			return candidate
		}
	}
	return baseName
}

func parseTemperatureSettings(r *http.Request) (*float64, bool, bool, error) {
	useTemperature := r.FormValue("use_temperature") == "on" || r.FormValue("use_temperature") == "1"
	raw := strings.TrimSpace(r.FormValue("temperature"))
	_, hasToggle := r.Form["use_temperature"]
	_, hasTemperature := r.Form["temperature"]
	provided := hasToggle || hasTemperature
	if raw == "" {
		if useTemperature {
			return nil, false, provided, errors.New("temperature is required when temperature sampling is enabled")
		}
		return nil, false, provided, nil
	}
	temperature, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(temperature) || math.IsInf(temperature, 0) || temperature < 0 {
		return nil, false, provided, errors.New("temperature must be a finite non-negative number")
	}
	return &temperature, useTemperature, provided, nil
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
	temperature, useTemperature, temperatureSettingProvided, err := parseTemperatureSettings(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	isPaid := r.FormValue("is_paid") == "on" || r.FormValue("is_paid") == "1"
	if r.FormValue("quick_model_switch") == "1" {
		isPaid = cur.IsPaid
		allowPriv = cur.AllowPrivateNetwork
	}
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
	var useTemperaturePtr *bool
	if temperatureSettingProvided {
		useTemperaturePtr = &useTemperature
	}
	updated, err := a.Providers.UpdateConnection(r.Context(), id, providers.UpdateConnectionInput{
		Name:                r.FormValue("name"),
		BaseURL:             baseURL,
		ModelID:             r.FormValue("model_id"),
		AuthMode:            r.FormValue("auth_mode"),
		TimeoutSeconds:      timeoutSec,
		ContextLimit:        ctxLim,
		MaxOutputTokens:     maxOut,
		Temperature:         temperature,
		UseTemperature:      useTemperaturePtr,
		IsPaid:              isPaid,
		AllowPrivateNetwork: allowPriv,
		Capabilities:        &caps,
	})
	if err != nil {
		http.Error(w, "failed to update provider connection: "+err.Error(), http.StatusBadRequest)
		return
	}
	apiKey := strings.TrimSpace(r.FormValue("api_key"))
	apiKeyEnv := strings.TrimSpace(r.FormValue("api_key_env"))
	if r.FormValue("quick_model_switch") != "1" && (apiKey != "" || apiKeyEnv != "") {
		if err := a.Providers.RotateCredential(r.Context(), id, apiKeyEnv, apiKey); err != nil {
			http.Error(w, "failed to rotate credential: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	a.syncModelSelection(r.Context(), updated.ID, updated.ModelID)
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=provider_updated"), http.StatusSeeOther)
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
	_, catalog, err := a.Providers.CheckConnectionCatalog(r.Context(), id)
	if err != nil {
		http.Redirect(w, r, "/settings?notice=provider_check_failed", http.StatusSeeOther)
		return
	}
	a.cacheProviderCatalog(id, catalog)
	http.Redirect(w, r, "/settings?notice=provider_checked", http.StatusSeeOther)
}

func (a *Application) handleListProviderModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	conn, err := a.Providers.GetConnection(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	models := a.cachedProviderModelsCtx(r.Context(), id)
	details, updatedAt := a.cachedProviderCatalogCtx(r.Context(), id)
	explicitRefresh := r.URL.Query().Get("refresh") == "1"
	if r.URL.Query().Get("cached") != "1" || explicitRefresh {
		checked, catalog, checkErr := a.Providers.CheckConnectionCatalog(r.Context(), id)
		err = checkErr
		if checkErr == nil {
			conn = checked
			a.cacheProviderCatalogCtx(r.Context(), id, catalog)
			models = modelIDsFromCatalog(catalog)
			details, updatedAt = a.cachedProviderCatalogCtx(r.Context(), id)
		}
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	models = appendMissingModels(models, conn.ModelID, a.chatRolesForConnection(r.Context(), conn.ID))
	if r.URL.Query().Get("chat") == "1" {
		selected := conn.ModelID
		if r.URL.Query().Get("selected") != "" {
			selected = ""
			for _, rp := range a.chatRolesForConnection(r.Context(), conn.ID) {
				if rp.ModelID == r.URL.Query().Get("selected") {
					selected = rp.ModelID
				}
			}
		}
		models = a.chatModelOptions(r.Context(), conn, models, selected)
		details = filterCatalogDetails(models, details)
	} else if len(models) > 0 {
		details = filterCatalogDetails(models, details)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"models":        models,
		"model_details": details,
		"updated_at":    updatedAt,
		"current":       conn.ModelID,
		"status":        conn.Status,
		"error":         errMsg,
	})
}

func appendMissingModels(models []string, current string, roles []providers.RoleProfile) []string {
	seen := make(map[string]bool, len(models)+len(roles)+1)
	for _, m := range models {
		seen[m] = true
	}
	if current != "" && !seen[current] {
		models = append(models, current)
		seen[current] = true
	}
	for _, rp := range roles {
		if rp.ModelID != "" && !seen[rp.ModelID] {
			models = append(models, rp.ModelID)
			seen[rp.ModelID] = true
		}
	}
	return models
}

func modelIDsFromCatalog(catalog []providers.ModelInfo) []string {
	ids := make([]string, 0, len(catalog))
	for _, m := range catalog {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func filterCatalogDetails(allowedIDs []string, catalog []providers.ModelInfo) []providers.ModelInfo {
	byID := make(map[string]providers.ModelInfo, len(catalog))
	for _, m := range catalog {
		byID[m.ID] = m
	}
	out := make([]providers.ModelInfo, 0, len(allowedIDs))
	for _, id := range allowedIDs {
		if m, ok := byID[id]; ok {
			out = append(out, m)
		} else {
			isFree := strings.HasSuffix(strings.ToLower(id), ":free")
			var freePtr *bool
			if isFree {
				freePtr = &isFree
			}
			out = append(out, providers.ModelInfo{
				ID:           id,
				IsFree:       freePtr,
				PricingKnown: isFree,
				Available:    len(catalog) == 0,
			})
		}
	}
	return out
}

func (a *Application) cacheProviderCatalog(connID string, catalog []providers.ModelInfo) {
	a.cacheProviderCatalogCtx(context.Background(), connID, catalog)
}

func (a *Application) cacheProviderCatalogCtx(ctx context.Context, connID string, catalog []providers.ModelInfo) {
	if connID == "" {
		return
	}
	ids := modelIDsFromCatalog(catalog)
	cpMeta := make([]providers.ModelInfo, len(catalog))
	copy(cpMeta, catalog)
	now := time.Now().UTC().Format(time.RFC3339)

	a.modelsMu.Lock()
	if a.modelsCache == nil {
		a.modelsCache = make(map[string][]string)
	}
	if a.modelsMetaCache == nil {
		a.modelsMetaCache = make(map[string][]providers.ModelInfo)
	}
	if a.modelsUpdatedAt == nil {
		a.modelsUpdatedAt = make(map[string]string)
	}
	a.modelsCache[connID] = ids
	a.modelsMetaCache[connID] = cpMeta
	a.modelsUpdatedAt[connID] = now
	a.modelsMu.Unlock()

	if a.Providers != nil {
		_ = a.Providers.SaveProviderCatalog(ctx, connID, cpMeta)
	}
}

func (a *Application) cachedProviderCatalog(connID string) ([]providers.ModelInfo, string) {
	return a.cachedProviderCatalogCtx(context.Background(), connID)
}

func (a *Application) cachedProviderCatalogCtx(ctx context.Context, connID string) ([]providers.ModelInfo, string) {
	if connID == "" {
		return nil, ""
	}
	a.modelsMu.RLock()
	src := a.modelsMetaCache[connID]
	upd := a.modelsUpdatedAt[connID]
	a.modelsMu.RUnlock()
	if len(src) > 0 {
		cp := make([]providers.ModelInfo, len(src))
		copy(cp, src)
		return cp, upd
	}
	if a.Providers != nil {
		if persisted, pUpd, err := a.Providers.ListProviderCatalog(ctx, connID); err == nil && len(persisted) > 0 {
			ids := modelIDsFromCatalog(persisted)
			a.modelsMu.Lock()
			if a.modelsCache == nil {
				a.modelsCache = make(map[string][]string)
			}
			if a.modelsMetaCache == nil {
				a.modelsMetaCache = make(map[string][]providers.ModelInfo)
			}
			if a.modelsUpdatedAt == nil {
				a.modelsUpdatedAt = make(map[string]string)
			}
			if len(a.modelsCache[connID]) == 0 {
				a.modelsCache[connID] = ids
			}
			a.modelsMetaCache[connID] = persisted
			a.modelsUpdatedAt[connID] = pUpd
			a.modelsMu.Unlock()
			cp := make([]providers.ModelInfo, len(persisted))
			copy(cp, persisted)
			return cp, pUpd
		}
	}
	return nil, ""
}

func (a *Application) cachedProviderModelsCtx(ctx context.Context, connID string) []string {
	if m := a.cachedProviderModels(connID); len(m) > 0 {
		return m
	}
	if meta, _ := a.cachedProviderCatalogCtx(ctx, connID); len(meta) > 0 {
		return modelIDsFromCatalog(meta)
	}
	return nil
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

func (a *Application) chatRolesForConnection(ctx context.Context, connID string) []providers.RoleProfile {
	roles, _ := a.Providers.ListRoleProfiles(ctx)
	var active []providers.RoleProfile
	for _, role := range roles {
		if role.RoleName == "conversation" && role.ConnectionID == connID {
			active = append(active, role)
		}
	}
	return active
}

func (a *Application) chatModelOptions(ctx context.Context, conn providers.Connection, models []string, selected string) []string {
	if conn.ID == "" {
		return nil
	}
	specialized := map[string]bool{}
	if conn.ProviderPreset == "nvidia" {
		for _, slot := range capabilities.NVIDIAFree().Slots {
			specialized[slot.ModelID] = true
		}
	}
	s, _ := capabilities.Load(ctx, a.Store.DB())
	for _, slots := range []map[string]capabilities.Slot{s.Recommended, s.Overrides} {
		for _, slot := range slots {
			if slot.ConnectionID == conn.ID {
				specialized[slot.ModelID] = true
			}
		}
	}
	profiles, _ := a.Providers.ListRoleProfiles(ctx)
	for _, role := range profiles {
		if role.ConnectionID == conn.ID && (role.RoleName == "vision" || role.RoleName == "asr" || role.RoleName == "text_norm") {
			specialized[role.ModelID] = true
		}
	}
	out := make([]string, 0, len(models)+1)
	seen := map[string]bool{}
	if selected != "" {
		seen[selected] = true
		out = append(out, selected)
	}
	for _, id := range models {
		if id != "" && !seen[id] && !specialized[id] && !specializedCatalogModel(id) {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}

func specializedCatalogModel(id string) bool {
	for _, token := range strings.FieldsFunc(strings.ToLower(id), func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == ':' || r == '.'
	}) {
		switch token {
		case "embed", "embedding", "embeddings", "rerank", "reranker", "whisper", "parakeet", "asr", "transcribe", "transcription", "tts", "parse", "translate", "ocr", "bge":
			return true
		}
	}
	return false
}

func pickPreferredChatModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	for _, pref := range []string{"llama-3.3", "llama-3.1", "gpt-4o", "deepseek", "qwen", "claude", "mistral", "gemma"} {
		for _, id := range models {
			if strings.Contains(strings.ToLower(id), pref) {
				return id
			}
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
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=role_saved"), http.StatusSeeOther)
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
// Supervisor, writer and critic may inherit the conversation profile.
func (a *Application) ResolveRoleSnapshot(ctx context.Context, target llm.RoleTarget) (llm.ResolvedProvider, error) {
	rp, ok, err := a.Providers.ResolveEffectiveRole(ctx, target.Role, target.ProjectID, target.ConversationID, target.TaskID)
	if err != nil {
		return llm.ResolvedProvider{}, err
	}
	if (!ok || rp.ConnectionID == "") && target.Role != "conversation" && target.Role != "asr" && target.Role != "executor" && target.Role != "memory" && target.Role != "vision" && target.Role != "text_norm" {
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
	if target.Role == "vision" && conn.Capabilities.Vision == providers.CapUnsupported {
		return llm.ResolvedProvider{}, llm.ErrVisionUnsupported
	}
	modelID := rp.ModelID
	if modelID == "" {
		modelID = conn.ModelID
	}
	return a.connectionLLM(ctx, conn, modelID, 0, false)
}

// ResolveRoleFallbacks returns up to 2 secondary enabled connections for the user as fallback providers.
func (a *Application) ResolveRoleFallbacks(ctx context.Context, target llm.RoleTarget, primary llm.ResolvedProvider) []llm.ResolvedProvider {
	if a.Providers == nil || domain.UserIDFromContext(ctx) == "" {
		return nil
	}
	conns, err := a.Providers.ListConnections(ctx)
	if err != nil {
		return nil
	}
	var out []llm.ResolvedProvider
	for _, conn := range conns {
		if conn.ID == primary.ConnectionID || !conn.Enabled || conn.Status == "auth_required" {
			continue
		}
		if target.Role == "vision" && conn.Capabilities.Vision == providers.CapUnsupported {
			continue
		}
		if target.Role == "asr" {
			continue
		}
		rp, err := a.connectionLLM(ctx, conn, conn.ModelID, 0, false)
		if err != nil {
			continue
		}
		out = append(out, rp)
		if len(out) >= 2 {
			break
		}
	}
	return out
}

func (a *Application) connectionKey(ctx context.Context, conn providers.Connection) (string, error) {
	if !conn.Enabled || conn.BaseURL == "" {
		return "", errors.New("provider connection is unavailable")
	}
	if capabilities.IsLocal(ctx) && (conn.Kind != "local" || !security.IsPrivateEndpoint(conn.BaseURL)) {
		return "", errors.New("local-only mode requires an approved local model")
	}
	if conn.AllowPrivateNetwork || conn.Kind == "local" {
		if !security.IsAllowedLocalEndpoint(conn.BaseURL, a.currentConfig().Execution.AllowedLocalEndpoints) {
			return "", errors.New("local endpoint is not permitted by admin network policy")
		}
	}
	return a.Providers.ResolveAPIKey(ctx, conn)
}

func (a *Application) connectionLLM(ctx context.Context, conn providers.Connection, modelID string, maxOutput int, vision bool) (llm.ResolvedProvider, error) {
	apiKey, err := a.connectionKey(ctx, conn)
	if err != nil {
		return llm.ResolvedProvider{}, err
	}
	cfgSnap := a.currentConfig()
	if maxOutput <= 0 {
		maxOutput = conn.MaxOutputTokens
	}
	ctxLimit := conn.ContextLimit
	if a.Providers != nil {
		ctxLimit = a.Providers.EffectiveContextLimit(ctx, conn, modelID)
	}
	prof := config.LLMProfile{
		Name:                  conn.Name,
		Provider:              conn.Protocol,
		BaseURL:               conn.BaseURL,
		APIKey:                apiKey,
		ModelID:               modelID,
		ContextLimit:          ctxLimit,
		MaxOutputTokens:       maxOutput,
		Temperature:           conn.Temperature,
		UseTemperature:        conn.UseTemperature,
		TimeoutSeconds:        conn.TimeoutSeconds,
		SupportsTools:         conn.Capabilities.Tools != providers.CapUnsupported,
		SupportsVision:        vision || conn.Capabilities.Vision != providers.CapUnsupported,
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
	if fRes, err := a.LLM.ResolveForRole(ctx, llm.RoleTarget{Role: "text_norm", ProjectID: projectID}); err == nil && fRes.Provider != nil {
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

	u.store.CompleteProviderRequest(ctx, reservationID, providerhttp.Attempts{Count: rec.RequestCount, Wait: time.Duration(rec.WaitMS) * time.Millisecond, RateLimited: rec.RateLimited, RetryAfter: time.Duration(rec.RetryAfterSeconds) * time.Second, RetryReservations: rec.RetryReservations}, usage.Event{
		UserID:          rec.UserID,
		ConnectionID:    rec.ConnectionID,
		ProviderPreset:  rec.ProviderPreset,
		ModelID:         rec.ModelID,
		RoleName:        rec.RoleName,
		ProjectID:       rec.ProjectID,
		TaskID:          rec.TaskID,
		RequestCount:    rec.RequestCount,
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
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=budget_saved"), http.StatusSeeOther)
}

func (a *Application) handleSaveUserRules(w http.ResponseWriter, r *http.Request) {
	enabled := r.FormValue("enabled") == "1" || r.FormValue("enabled") == "on"
	rulesText := r.FormValue("rules_text")
	presetName := r.FormValue("preset_name")
	if err := a.Providers.SaveUserRules(r.Context(), enabled, rulesText, presetName); err != nil {
		http.Error(w, "failed to save user rules: "+err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, safeInternalRedirect(r.FormValue("next"), "/settings?notice=rules_saved#interface"), http.StatusSeeOther)
}
