package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/security"
)

type cloudflareDecisionRecord struct {
	Enabled         bool
	AccountID       string
	APIToken        string
	HasToken        bool
	TokenNonce      string
	TokenCiphertext string
	TokenEnv        string
	ModelID         string
	ModelSelector   string
	BaseURL         string
	Mode            string
	Primary         string
	Fallback        string
	TimeoutMS       int
	TotalBudgetMS   int
	MaxConcurrent   int
	DailyAllowance  float64
	UsageLimitPct   float64
	PaidOverflow    bool
	CustomModels    []string
	Tariffs         map[string]decision.CloudflareTariff
	CatalogCache    []decision.CloudflareCatalogEntry
	CatalogUpdated  string
}

func defaultCloudflareDecisionRecord() cloudflareDecisionRecord {
	return cloudflareDecisionRecord{
		ModelID:        decision.DefaultCloudflareModelID,
		TimeoutMS:      int(decision.DefaultCloudflareTimeout.Milliseconds()),
		TotalBudgetMS:  int(decision.DefaultRouterTotalBudget.Milliseconds()),
		MaxConcurrent:  decision.DefaultCloudflareMaxConcurrent,
		DailyAllowance: decision.DefaultCloudflareDailyAllowance,
		UsageLimitPct:  decision.DefaultCloudflareUsageLimitPct,
		Tariffs:        decision.DefaultCloudflareTariffs(),
	}
}

func loadCloudflareDecisionRecord(ctx context.Context, db *sql.DB, vault *security.Vault) (cloudflareDecisionRecord, bool, error) {
	rec := defaultCloudflareDecisionRecord()
	if db == nil {
		return rec, false, nil
	}
	var enabledInt, paidInt int
	var customJSON, tariffsJSON, catalogJSON string
	err := db.QueryRowContext(ctx, `
		SELECT enabled, account_id, token_nonce, token_ciphertext, token_env,
		       model_id, model_selector, base_url, mode, primary_provider, fallback_provider,
		       timeout_ms, total_budget_ms, max_concurrent,
		       daily_allowance_neurons, usage_limit_pct, paid_overflow,
		       custom_models_json, tariffs_json, catalog_cache_json, catalog_updated_at
		FROM decision_cloud_config
		WHERE id = 'cloudflare'`).Scan(
		&enabledInt, &rec.AccountID, &rec.TokenNonce, &rec.TokenCiphertext, &rec.TokenEnv,
		&rec.ModelID, &rec.ModelSelector, &rec.BaseURL, &rec.Mode, &rec.Primary, &rec.Fallback,
		&rec.TimeoutMS, &rec.TotalBudgetMS, &rec.MaxConcurrent,
		&rec.DailyAllowance, &rec.UsageLimitPct, &paidInt,
		&customJSON, &tariffsJSON, &catalogJSON, &rec.CatalogUpdated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	rec.Enabled = enabledInt != 0
	rec.PaidOverflow = paidInt != 0
	if strings.TrimSpace(rec.ModelID) == "" {
		rec.ModelID = decision.DefaultCloudflareModelID
	}
	if rec.TimeoutMS <= 0 {
		rec.TimeoutMS = int(decision.DefaultCloudflareTimeout.Milliseconds())
	}
	if rec.TotalBudgetMS <= 0 {
		rec.TotalBudgetMS = int(decision.DefaultRouterTotalBudget.Milliseconds())
	}
	if rec.MaxConcurrent <= 0 {
		rec.MaxConcurrent = decision.DefaultCloudflareMaxConcurrent
	}
	if rec.DailyAllowance <= 0 {
		rec.DailyAllowance = decision.DefaultCloudflareDailyAllowance
	}
	if rec.UsageLimitPct <= 0 || rec.UsageLimitPct > 100 {
		rec.UsageLimitPct = decision.DefaultCloudflareUsageLimitPct
	}
	_ = json.Unmarshal([]byte(customJSON), &rec.CustomModels)
	if err := json.Unmarshal([]byte(tariffsJSON), &rec.Tariffs); err != nil || len(rec.Tariffs) == 0 {
		rec.Tariffs = decision.DefaultCloudflareTariffs()
	} else {
		for k, v := range decision.DefaultCloudflareTariffs() {
			if _, exists := rec.Tariffs[k]; !exists {
				rec.Tariffs[k] = v
			}
		}
	}
	_ = json.Unmarshal([]byte(catalogJSON), &rec.CatalogCache)

	if rec.TokenCiphertext != "" && vault != nil {
		if plain, decErr := vault.Open(rec.TokenNonce, rec.TokenCiphertext, "decision:cloudflare:"+rec.AccountID); decErr == nil {
			rec.APIToken = plain
			rec.HasToken = true
		}
	}
	if rec.APIToken == "" && strings.TrimSpace(rec.TokenEnv) != "" {
		if envVal := strings.TrimSpace(os.Getenv(rec.TokenEnv)); envVal != "" {
			rec.APIToken = envVal
			rec.HasToken = true
		}
	}
	return rec, true, nil
}

func saveCloudflareDecisionRecord(ctx context.Context, db *sql.DB, vault *security.Vault, rec *cloudflareDecisionRecord, newToken string, clearToken bool) error {
	if db == nil {
		return errors.New("database unavailable")
	}
	if clearToken {
		rec.TokenNonce = ""
		rec.TokenCiphertext = ""
		rec.APIToken = ""
		rec.HasToken = false
	} else if strings.TrimSpace(newToken) != "" {
		if vault == nil {
			return errors.New("credential vault unavailable")
		}
		nonce, ct, err := vault.Seal(strings.TrimSpace(newToken), "decision:cloudflare:"+strings.TrimSpace(rec.AccountID))
		if err != nil {
			return err
		}
		rec.TokenNonce = nonce
		rec.TokenCiphertext = ct
		rec.APIToken = strings.TrimSpace(newToken)
		rec.HasToken = true
	} else if rec.TokenCiphertext != "" && vault != nil {
		// Re-seal if AccountID changed while keeping existing token.
		if rec.APIToken != "" {
			if nonce, ct, err := vault.Seal(rec.APIToken, "decision:cloudflare:"+strings.TrimSpace(rec.AccountID)); err == nil {
				rec.TokenNonce = nonce
				rec.TokenCiphertext = ct
			}
		}
	}

	customJSON, _ := json.Marshal(rec.CustomModels)
	tariffsJSON, _ := json.Marshal(rec.Tariffs)
	catalogJSON, _ := json.Marshal(rec.CatalogCache)
	enabledInt := 0
	if rec.Enabled {
		enabledInt = 1
	}
	paidInt := 0
	if rec.PaidOverflow {
		paidInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	_, err := db.ExecContext(ctx, `
		INSERT INTO decision_cloud_config (
			id, enabled, account_id, token_nonce, token_ciphertext, token_env,
			model_id, model_selector, base_url, mode, primary_provider, fallback_provider,
			timeout_ms, total_budget_ms, max_concurrent,
			daily_allowance_neurons, usage_limit_pct, paid_overflow,
			custom_models_json, tariffs_json, catalog_cache_json, catalog_updated_at, updated_at
		) VALUES ('cloudflare', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			account_id = excluded.account_id,
			token_nonce = excluded.token_nonce,
			token_ciphertext = excluded.token_ciphertext,
			token_env = excluded.token_env,
			model_id = excluded.model_id,
			model_selector = excluded.model_selector,
			base_url = excluded.base_url,
			mode = excluded.mode,
			primary_provider = excluded.primary_provider,
			fallback_provider = excluded.fallback_provider,
			timeout_ms = excluded.timeout_ms,
			total_budget_ms = excluded.total_budget_ms,
			max_concurrent = excluded.max_concurrent,
			daily_allowance_neurons = excluded.daily_allowance_neurons,
			usage_limit_pct = excluded.usage_limit_pct,
			paid_overflow = excluded.paid_overflow,
			custom_models_json = excluded.custom_models_json,
			tariffs_json = excluded.tariffs_json,
			catalog_cache_json = excluded.catalog_cache_json,
			catalog_updated_at = excluded.catalog_updated_at,
			updated_at = excluded.updated_at`,
		enabledInt, strings.TrimSpace(rec.AccountID), rec.TokenNonce, rec.TokenCiphertext, strings.TrimSpace(rec.TokenEnv),
		strings.TrimSpace(rec.ModelID), strings.TrimSpace(rec.ModelSelector), strings.TrimSpace(rec.BaseURL),
		rec.Mode, rec.Primary, rec.Fallback,
		rec.TimeoutMS, rec.TotalBudgetMS, rec.MaxConcurrent,
		rec.DailyAllowance, rec.UsageLimitPct, paidInt,
		string(customJSON), string(tariffsJSON), string(catalogJSON), rec.CatalogUpdated, now,
	)
	return err
}

func (a *Application) buildCloudflareConfig(rec cloudflareDecisionRecord) decision.CloudflareConfig {
	var redactFn func(string) string
	if a.Redactor != nil {
		redactFn = a.Redactor.Redact
	}
	selector := strings.TrimSpace(rec.ModelSelector)
	ctxWin := decision.DefaultCloudflareContextWindow
	maxQ := decision.DefaultCloudflareMaxQuestions
	if t, ok := rec.Tariffs[rec.ModelID]; ok {
		if selector == "" && t.ModelSelector != "" {
			selector = t.ModelSelector
		}
		if t.ContextWindow > 0 {
			ctxWin = t.ContextWindow
		}
		if t.MaxQuestions > 0 {
			maxQ = t.MaxQuestions
		}
	}
	return decision.CloudflareConfig{
		Enabled:       rec.Enabled,
		AccountID:     rec.AccountID,
		APIToken:      rec.APIToken,
		ModelID:       rec.ModelID,
		ModelSelector: selector,
		ContextWindow: ctxWin,
		MaxQuestions:  maxQ,
		BaseURL:       rec.BaseURL,
		Timeout:       time.Duration(rec.TimeoutMS) * time.Millisecond,
		MaxConcurrent: rec.MaxConcurrent,
		BudgetPolicy: decision.BudgetPolicy{
			DailyAllowance: rec.DailyAllowance,
			UsageLimitPct:  rec.UsageLimitPct,
			PaidOverflow:   rec.PaidOverflow,
		},
		Tariffs:       rec.Tariffs,
		BudgetTracker: a.CloudflareBudget,
		RedactFunc:    redactFn,
	}
}

func mergedCloudflareCatalog(rec cloudflareDecisionRecord) []decision.CloudflareCatalogEntry {
	seen := make(map[string]bool)
	var out []decision.CloudflareCatalogEntry
	add := func(e decision.CloudflareCatalogEntry) {
		if e.ID == "" || seen[e.ID] {
			return
		}
		seen[e.ID] = true
		if e.ModelSelector == "" {
			e.ModelSelector = strings.TrimPrefix(e.ID, "@cf/cloudflare/")
		}
		if e.ContextWindow <= 0 {
			e.ContextWindow = decision.DefaultCloudflareContextWindow
		}
		if e.MaxQuestions <= 0 {
			e.MaxQuestions = decision.DefaultCloudflareMaxQuestions
		}
		if t, ok := rec.Tariffs[e.ID]; ok {
			e.Pricing = t
			if t.ModelSelector != "" {
				e.ModelSelector = t.ModelSelector
			}
			if t.ContextWindow > 0 {
				e.ContextWindow = t.ContextWindow
			}
			if t.MaxQuestions > 0 {
				e.MaxQuestions = t.MaxQuestions
			}
			if len(t.Capabilities) > 0 {
				e.Capabilities = t.Capabilities
			}
			if t.Known {
				e.TariffKnown = true
			}
		}
		out = append(out, e)
	}
	for _, e := range decision.BuiltinCloudflareCatalog() {
		add(e)
	}
	for _, e := range rec.CatalogCache {
		add(e)
	}
	for _, id := range rec.CustomModels {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		add(decision.CloudflareCatalogEntry{
			ID:     id,
			Name:   id,
			Source: "custom",
		})
	}
	return out
}

func (a *Application) handleCloudflareDecisionGet(w http.ResponseWriter, r *http.Request) {
	rec, _, err := loadCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault)
	if err != nil {
		http.Error(w, "failed to load cloudflare decision settings", http.StatusInternalServerError)
		return
	}
	policy := decision.NormalizeBudgetPolicy(decision.BudgetPolicy{
		DailyAllowance: rec.DailyAllowance,
		UsageLimitPct:  rec.UsageLimitPct,
		PaidOverflow:   rec.PaidOverflow,
	})
	var budgetStatus decision.BudgetStatus
	if a.CloudflareBudget != nil {
		budgetStatus, _ = a.CloudflareBudget.Status(r.Context(), rec.AccountID, policy)
	}
	var routerStatus decision.RouterStatus
	if a.DecisionRouter != nil {
		routerStatus = a.DecisionRouter.Status()
	}
	mode := rec.Mode
	if mode == "" {
		mode = routerStatus.Mode
	}
	if mode == "" {
		mode = decision.ModeLocalOnly
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":         rec.Enabled,
		"account_id":      rec.AccountID,
		"has_token":       rec.HasToken,
		"token_env":       rec.TokenEnv,
		"model_id":        rec.ModelID,
		"model_selector":  rec.ModelSelector,
		"base_url":        rec.BaseURL,
		"mode":            mode,
		"primary":         routerStatus.Primary,
		"fallback":        routerStatus.Fallback,
		"timeout_ms":      rec.TimeoutMS,
		"total_budget_ms": rec.TotalBudgetMS,
		"max_concurrent":  rec.MaxConcurrent,
		"budget_policy":   policy,
		"budget_status":   budgetStatus,
		"tariffs":         rec.Tariffs,
		"custom_models":   rec.CustomModels,
		"catalog":         mergedCloudflareCatalog(rec),
		"catalog_updated": rec.CatalogUpdated,
		"router_status":   routerStatus,
	})
}

func (a *Application) handleCloudflareDecisionSettings(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var in struct {
		Enabled        *bool                      `json:"enabled"`
		AccountID      *string                    `json:"account_id"`
		APIToken       *string                    `json:"api_token"`
		ClearToken     bool                       `json:"clear_token"`
		TokenEnv       *string                    `json:"token_env"`
		ModelID        *string                    `json:"model_id"`
		ModelSelector  *string                    `json:"model_selector"`
		BaseURL        *string                    `json:"base_url"`
		Mode           *string                    `json:"mode"`
		Primary        *string                    `json:"primary"`
		Fallback       *string                    `json:"fallback"`
		TimeoutMS      *int                       `json:"timeout_ms"`
		TotalBudgetMS  *int                       `json:"total_budget_ms"`
		MaxConcurrent  *int                       `json:"max_concurrent"`
		DailyAllowance *float64                   `json:"daily_allowance_neurons"`
		UsageLimitPct  *float64                   `json:"usage_limit_pct"`
		PaidOverflow   *bool                      `json:"paid_overflow"`
		CustomModelAdd string                     `json:"custom_model_add"`
		TariffUpdate   *decision.CloudflareTariff `json:"tariff_update"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		http.Error(w, "invalid cloudflare decision settings payload", http.StatusBadRequest)
		return
	}

	rec, exists, err := loadCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault)
	if err != nil {
		http.Error(w, "failed to load current settings", http.StatusInternalServerError)
		return
	}
	wasEnabled := rec.Enabled

	if in.Enabled != nil {
		rec.Enabled = *in.Enabled
	}
	if in.AccountID != nil {
		rec.AccountID = strings.TrimSpace(*in.AccountID)
	}
	if in.TokenEnv != nil {
		rec.TokenEnv = strings.TrimSpace(*in.TokenEnv)
	}
	if in.ModelID != nil && strings.TrimSpace(*in.ModelID) != "" {
		rec.ModelID = strings.TrimSpace(*in.ModelID)
	}
	if in.ModelSelector != nil {
		rec.ModelSelector = strings.TrimSpace(*in.ModelSelector)
	}
	if in.BaseURL != nil {
		rec.BaseURL = strings.TrimSpace(*in.BaseURL)
	}
	if in.TimeoutMS != nil {
		if *in.TimeoutMS < 200 || *in.TimeoutMS > 60000 {
			http.Error(w, "timeout_ms must be between 200 and 60000", http.StatusBadRequest)
			return
		}
		rec.TimeoutMS = *in.TimeoutMS
	}
	if in.TotalBudgetMS != nil {
		if *in.TotalBudgetMS < 500 || *in.TotalBudgetMS > 120000 {
			http.Error(w, "total_budget_ms must be between 500 and 120000", http.StatusBadRequest)
			return
		}
		rec.TotalBudgetMS = *in.TotalBudgetMS
	}
	if in.MaxConcurrent != nil {
		if *in.MaxConcurrent < 1 || *in.MaxConcurrent > 32 {
			http.Error(w, "max_concurrent must be between 1 and 32", http.StatusBadRequest)
			return
		}
		rec.MaxConcurrent = *in.MaxConcurrent
	}
	if in.DailyAllowance != nil {
		if *in.DailyAllowance <= 0 {
			http.Error(w, "daily_allowance_neurons must be positive", http.StatusBadRequest)
			return
		}
		rec.DailyAllowance = *in.DailyAllowance
	}
	if in.UsageLimitPct != nil {
		if *in.UsageLimitPct <= 0 || *in.UsageLimitPct > 100 {
			http.Error(w, "usage_limit_pct must be between 1 and 100", http.StatusBadRequest)
			return
		}
		rec.UsageLimitPct = *in.UsageLimitPct
	}
	if in.PaidOverflow != nil {
		rec.PaidOverflow = *in.PaidOverflow
	}
	if customID := strings.TrimSpace(in.CustomModelAdd); customID != "" {
		found := false
		for _, existing := range rec.CustomModels {
			if existing == customID {
				found = true
				break
			}
		}
		if !found {
			rec.CustomModels = append(rec.CustomModels, customID)
		}
	}
	if in.TariffUpdate != nil && strings.TrimSpace(in.TariffUpdate.ModelID) != "" {
		t := *in.TariffUpdate
		t.ModelID = strings.TrimSpace(t.ModelID)
		if t.NeuronsPer1KInput < 0 || t.NeuronsPer1KOutput < 0 || t.NeuronsPerRequestBase < 0 {
			http.Error(w, "tariff values cannot be negative", http.StatusBadRequest)
			return
		}
		t.Known = t.NeuronsPer1KInput > 0 || t.NeuronsPer1KOutput > 0 || t.NeuronsPerRequestBase > 0
		t.Source = "custom"
		if rec.Tariffs == nil {
			rec.Tariffs = decision.DefaultCloudflareTariffs()
		}
		rec.Tariffs[t.ModelID] = t
	}

	if in.Mode != nil && strings.TrimSpace(*in.Mode) != "" {
		rec.Mode = decision.NormalizeMode(*in.Mode)
	}
	if in.Primary != nil {
		rec.Primary = strings.TrimSpace(*in.Primary)
	}
	if in.Fallback != nil {
		rec.Fallback = strings.TrimSpace(*in.Fallback)
	}

	// Apply recommended defaults when Cloudflare is explicitly enabled for the first time
	// without overriding an already-configured routing mode.
	if rec.Enabled && (!wasEnabled || !exists) && in.Mode == nil {
		if rec.Mode == "" || rec.Mode == decision.ModeLocalOnly {
			rec.Mode = decision.ModeCloudFirst
			rec.Primary = decision.ProviderKindCloud
			if a.DecisionRouter != nil && a.DecisionRouter.Status().LocalAvailable {
				rec.Fallback = decision.ProviderKindLocal
			} else {
				rec.Fallback = decision.ProviderKindNone
			}
		}
	}
	if rec.Mode == "" {
		rec.Mode = decision.ModeLocalOnly
	}

	newToken := ""
	if in.APIToken != nil {
		newToken = strings.TrimSpace(*in.APIToken)
	}
	if err := saveCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault, &rec, newToken, in.ClearToken); err != nil {
		msg := err.Error()
		if a.Redactor != nil {
			msg = a.Redactor.Redact(msg)
		}
		http.Error(w, msg, http.StatusInternalServerError)
		return
	}
	if rec.APIToken != "" && a.Redactor != nil {
		a.Redactor.AddSecrets(rec.APIToken)
	}

	if a.CloudflareDecision != nil {
		a.CloudflareDecision.Reconfigure(a.buildCloudflareConfig(rec))
	}
	if a.DecisionRouter != nil {
		a.DecisionRouter.SetPolicy(rec.Mode, rec.Primary, rec.Fallback, time.Duration(rec.TotalBudgetMS)*time.Millisecond)
		localAvail := a.DecisionRouter.Status().LocalAvailable
		a.Decision.ReplaceProvider(a.DecisionRouter, localAvail || rec.Enabled)
	}

	a.handleCloudflareDecisionGet(w, r)
}

func (a *Application) handleCloudflareDecisionTest(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var in struct {
		AccountID string `json:"account_id"`
		APIToken  string `json:"api_token"`
		ModelID   string `json:"model_id"`
		BaseURL   string `json:"base_url"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in)

	rec, _, err := loadCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault)
	if err != nil {
		http.Error(w, "failed to load cloudflare settings", http.StatusInternalServerError)
		return
	}

	useSaved := strings.TrimSpace(in.AccountID) == "" && strings.TrimSpace(in.APIToken) == "" && strings.TrimSpace(in.BaseURL) == ""
	testModel := strings.TrimSpace(in.ModelID)
	if testModel == "" {
		testModel = rec.ModelID
	}
	tariffKnown := false
	if t, ok := rec.Tariffs[testModel]; ok && t.Known && (t.NeuronsPer1KInput > 0 || t.NeuronsPer1KOutput > 0 || t.NeuronsPerRequestBase > 0) {
		tariffKnown = true
	}
	if useSaved && a.CloudflareDecision != nil {
		latency, testErr := a.CloudflareDecision.TestConnection(r.Context(), strings.TrimSpace(in.ModelID))
		st := a.CloudflareDecision.Status()
		errMsg := ""
		if testErr != nil {
			errMsg = testErr.Error()
			if a.Redactor != nil {
				errMsg = a.Redactor.Redact(errMsg)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           testErr == nil,
			"latency_ms":   latency.Milliseconds(),
			"state":        st.State,
			"tariff_known": tariffKnown,
			"error":        errMsg,
		})
		return
	}

	// Ephemeral probe with provided credentials (do not persist unsaved credentials).
	if strings.TrimSpace(in.AccountID) != "" {
		rec.AccountID = strings.TrimSpace(in.AccountID)
	}
	if strings.TrimSpace(in.APIToken) != "" {
		rec.APIToken = strings.TrimSpace(in.APIToken)
	}
	if strings.TrimSpace(in.ModelID) != "" {
		rec.ModelID = strings.TrimSpace(in.ModelID)
	}
	if strings.TrimSpace(in.BaseURL) != "" {
		rec.BaseURL = strings.TrimSpace(in.BaseURL)
	}
	rec.Enabled = true
	probeProv := decision.NewCloudflareProvider(a.buildCloudflareConfig(rec))
	latency, testErr := probeProv.TestConnection(r.Context(), rec.ModelID)
	st := probeProv.Status()
	errMsg := ""
	if testErr != nil {
		errMsg = testErr.Error()
		if a.Redactor != nil {
			errMsg = a.Redactor.Redact(errMsg)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           testErr == nil,
		"latency_ms":   latency.Milliseconds(),
		"state":        st.State,
		"tariff_known": tariffKnown,
		"error":        errMsg,
	})
}

func (a *Application) handleCloudflareDecisionCatalogRefresh(w http.ResponseWriter, r *http.Request) {
	if a.CloudflareDecision == nil {
		http.Error(w, "cloudflare provider unavailable", http.StatusServiceUnavailable)
		return
	}
	entries, err := a.CloudflareDecision.RefreshCatalog(r.Context())
	if err != nil {
		msg := err.Error()
		if a.Redactor != nil {
			msg = a.Redactor.Redact(msg)
		}
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	rec, _, loadErr := loadCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault)
	if loadErr == nil {
		rec.CatalogCache = entries
		rec.CatalogUpdated = time.Now().UTC().Format(time.RFC3339)
		// Never auto-switch rec.ModelID on catalog refresh.
		_ = saveCloudflareDecisionRecord(r.Context(), a.Store.DB(), a.Vault, &rec, "", false)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"catalog":         mergedCloudflareCatalog(rec),
		"catalog_updated": rec.CatalogUpdated,
	})
}
