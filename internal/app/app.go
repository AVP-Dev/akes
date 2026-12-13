package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/decision"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execruntime"
	"github.com/AVP-Dev/akes/internal/execution"
	"github.com/AVP-Dev/akes/internal/gateway"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/hostfs"
	"github.com/AVP-Dev/akes/internal/hosttools"
	"github.com/AVP-Dev/akes/internal/hybrid"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/mcp"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/modelmanager"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/policy"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/reader"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/scheduler"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/skills"
	"github.com/AVP-Dev/akes/internal/speech"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/terminal"
	akestimezone "github.com/AVP-Dev/akes/internal/timezone"
	"github.com/AVP-Dev/akes/internal/tools"
	"github.com/AVP-Dev/akes/internal/usage"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
	"github.com/AVP-Dev/akes/internal/webtools"
)

// Application wires all AKES modular monolith subsystems together.
type Application struct {
	StartedAt          time.Time
	cfgMu              sync.RWMutex
	Config             *config.Config
	Store              *storage.Store
	Users              *users.Store
	Vault              *security.Vault
	Providers          *providers.Store
	Usage              *usage.Store
	Logger             *observability.Logger
	Redactor           *security.Redactor
	LLM                *llm.Manager
	Decision           *decision.Service
	DecisionModel      decision.ModelProvider
	DecisionRouter     *decision.Router
	CloudflareDecision *decision.CloudflareProvider
	CloudflareBudget   *decision.BudgetTracker
	LocalModels        *modelmanager.Manager
	Registry           *tools.Registry
	Memory             *memory.Store
	Git                *git.Client
	GitHub             *github.Client
	Projects           *projects.Service
	ProjectOps         *projects.Operations
	Approvals          *approvals.Service
	Tasks              *tasks.Service
	Reviews            *review.Store
	Critic             *review.Critic
	Agents             *agents.Manager
	Runner             *execution.Runner
	ExecRuntime        *execruntime.Service
	Hybrid             *hybrid.BridgeManager
	Attachments        *attachments.Store
	ASR                *speech.OpenAIASR
	Conversation       *conversation.Service
	Reader             *reader.Service
	Scheduler          *scheduler.Scheduler
	Telegram           *gateway.TelegramGateway
	TerminalActions    *terminal.ActionStore
	Policy             *policy.Service
	MCPClients         []*mcp.Client
	Web                *web.Server

	mcpWG           sync.WaitGroup
	decisionModelMu sync.Mutex
	ghStoreOnce     sync.Once
	ghAccounts      *github.Store
	authStop        chan struct{}
	authDone        chan struct{}
	bgCtx           context.Context
	bgCancel        context.CancelFunc
	bgWG            sync.WaitGroup
	modelsMu        sync.RWMutex
	modelsCache     map[string][]string
	modelsMetaCache map[string][]providers.ModelInfo
	modelsUpdatedAt map[string]string
	verCache        versionCache
}

// New initializes the complete AKES application stack.
func New(cfg *config.Config, cfgPath string) (*Application, error) {
	if err := cfg.EnsureStorageDirs(); err != nil {
		return nil, err
	}
	redactor := security.NewRedactor(cfg.KnownSecrets()...)
	logger, err := observability.NewLogger(
		filepath.Join(cfg.Storage.LogsDir, "akes.log"),
		cfg.Storage.LogMaxBytes,
		cfg.Storage.LogKeepFiles,
		redactor,
	)
	if err != nil {
		return nil, err
	}
	store, err := storage.Open(cfg.Storage.DBPath)
	if err != nil {
		_ = logger.Close()
		return nil, err
	}
	vaultKeyPath := filepath.Join(cfg.Storage.DataDir, ".akes.master.key")
	useKeyring := strings.EqualFold(strings.TrimSpace(cfg.Server.RuntimeMode), "desktop") ||
		strings.TrimSpace(os.Getenv("AKES_VAULT_KEYRING")) == "1"
	vault, vaultStatus, vErr := security.OpenOrCreateVaultWithOptions(security.VaultOptions{
		KeyPath:      vaultKeyPath,
		UseOSKeyring: useKeyring,
	})
	if vErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, vErr
	}
	if vaultStatus.Warning != "" {
		logger.Warn(context.Background(), "credential vault opened with fallback", "source", vaultStatus.Source, "warning", vaultStatus.Warning)
	} else if vaultStatus.Migrated || vaultStatus.Recovered {
		logger.Info(context.Background(), "credential vault state updated", "source", vaultStatus.Source, "migrated", vaultStatus.Migrated, "recovered", vaultStatus.Recovered)
	}
	provStore := providers.NewStore(store, vault, redactor)
	usageStore := usage.NewStore(store)
	provStore.SetRequestUsage(usageStore)

	userStore := users.NewStore(store)
	if migrated, adminID, mErr := userStore.MigrateSingleUser(context.Background(), cfg); mErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, mErr
	} else if migrated {
		store.RecordAudit(context.Background(), "auth", "migrate_single_user", "system", "user", adminID, "ok", nil)
		_ = provStore.MigrateLegacyLLMConfig(context.Background(), adminID, cfg)
	}

	providerhttp.ConfigureNVIDIA(cfg.LLM.NVIDIARPM, cfg.LLM.NVIDIAConcurrency)
	llmMgr := llm.NewManager(cfg.LLM, redactor)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	committed := false
	defer func() {
		if !committed {
			bgCancel()
		}
	}()
	var appRef *Application
	var decisionModel decision.ModelProvider
	decisionService := decision.NewService(nil, false)
	cfBudget := decision.NewBudgetTracker(store.DB())
	cfRec, cfFound, cfLoadErr := loadCloudflareDecisionRecord(context.Background(), store.DB(), vault)
	if cfLoadErr != nil {
		logger.Warn(context.Background(), "failed to load cloudflare decision settings", "error", cfLoadErr.Error())
	}
	if cfRec.APIToken != "" && redactor != nil {
		redactor.AddSecrets(cfRec.APIToken)
	}
	cfProvider := decision.NewCloudflareProvider(decision.CloudflareConfig{
		Enabled:       cfRec.Enabled,
		AccountID:     cfRec.AccountID,
		APIToken:      cfRec.APIToken,
		ModelID:       cfRec.ModelID,
		ModelSelector: cfRec.ModelSelector,
		BaseURL:       cfRec.BaseURL,
		Timeout:       time.Duration(cfRec.TimeoutMS) * time.Millisecond,
		MaxConcurrent: cfRec.MaxConcurrent,
		BudgetPolicy: decision.BudgetPolicy{
			DailyAllowance: cfRec.DailyAllowance,
			UsageLimitPct:  cfRec.UsageLimitPct,
			PaidOverflow:   cfRec.PaidOverflow,
		},
		Tariffs:       cfRec.Tariffs,
		BudgetTracker: cfBudget,
		RedactFunc:    redactor.Redact,
	})
	routerMode := cfg.Decision.Mode
	if cfFound && cfRec.Mode != "" {
		routerMode = cfRec.Mode
	}
	if routerMode == "" {
		routerMode = decision.ModeLocalOnly
	}
	decisionRouter := decision.NewRouter(nil, cfProvider, routerMode, cfRec.Primary, cfRec.Fallback, time.Duration(cfRec.TotalBudgetMS)*time.Millisecond)
	effectiveDecisionTimeout := func() time.Duration {
		timeoutMS := cfg.Decision.TimeoutMillis
		if appRef != nil {
			if cur := appRef.currentConfig().Decision.TimeoutMillis; cur > 0 {
				timeoutMS = cur
			}
		}
		d := time.Duration(timeoutMS) * time.Millisecond
		if d <= 0 {
			d = 8000 * time.Millisecond
		}
		// Only extend timeout for local model cold start; cloud-only requests should fail fast.
		st := decisionRouter.Status()
		localActive := st.LocalAvailable && st.Mode != decision.ModeCloudOnly
		if localActive && !decisionService.IsWarm() && d < 25*time.Second {
			d = 25 * time.Second
		}
		return d
	}
	warmupDecisionProvider := func(provider decision.ModelProvider) {
		pinger, ok := provider.(interface{ Ping(context.Context) error })
		if !ok || provider == nil || appRef == nil {
			return
		}
		appRef.bgWG.Add(1)
		go func() {
			defer appRef.bgWG.Done()
			warmCtx, cancel := context.WithTimeout(bgCtx, decision.DefaultJulia2StartTimeout)
			defer cancel()
			if err := pinger.Ping(warmCtx); err != nil && bgCtx.Err() == nil {
				logger.Warn(context.Background(), "local decision model warmup failed", "error", err.Error())
			} else if err == nil {
				logger.Info(context.Background(), "local decision model warmed up and ready")
			}
		}()
	}
	if cfg.Decision.Enabled {
		var adapter decision.ModelProvider
		var decisionErr error
		if strings.Contains(strings.ToLower(cfg.Decision.ModelID), "julia-2") || strings.HasSuffix(strings.ToLower(cfg.Decision.ModelPath), ".safetensors") {
			precision := "int8"
			if strings.Contains(strings.ToLower(cfg.Decision.ModelID), "int4") || strings.Contains(strings.ToLower(cfg.Decision.ModelPath), "int4") {
				precision = "int4"
			}
			modelDir := cfg.Decision.ModelPath
			if strings.HasSuffix(strings.ToLower(modelDir), ".safetensors") {
				parent := filepath.Dir(modelDir)
				if filepath.Base(parent) == "int8" || filepath.Base(parent) == "int4" {
					modelDir = filepath.Dir(parent)
				} else {
					modelDir = parent
				}
			}
			adapter, decisionErr = decision.NewJulia2Adapter(decision.Julia2Config{
				PythonPath:   cfg.Decision.RuntimePath,
				ModelDir:     modelDir,
				Precision:    precision,
				CPUThreads:   cfg.Decision.CPUThreads,
				ModelID:      cfg.Decision.ModelID,
				ModelVersion: cfg.Decision.ModelVersion,
			})
		} else {
			adapter, decisionErr = decision.NewJuliaAdapter(decision.JuliaConfig{
				RuntimePath:       cfg.Decision.RuntimePath,
				ModelPath:         cfg.Decision.ModelPath,
				TokenizerPath:     cfg.Decision.TokenizerPath,
				RuntimeAPIVersion: cfg.Decision.RuntimeAPIVersion,
				CPUThreads:        cfg.Decision.CPUThreads,
				ModelID:           cfg.Decision.ModelID,
				ModelVersion:      cfg.Decision.ModelVersion,
			})
		}
		if decisionErr != nil {
			logger.Warn(context.Background(), "local decision service unavailable; continuing without decision hints", "error", decisionErr.Error())
		} else {
			decisionModel = adapter
			decisionRouter.SetLocal(adapter)
		}
	}
	if decisionModel != nil || cfRec.Enabled {
		decisionService.ReplaceProvider(decisionRouter, true)
	}
	localModels, modelManagerErr := modelmanager.New(store.DB(), filepath.Join(cfg.Storage.DataDir, "models"), func(ctx context.Context, model modelmanager.Model) error {
		if strings.EqualFold(model.Adapter, "julia2") {
			precision := "int8"
			if strings.Contains(strings.ToLower(model.Format), "int4") || strings.Contains(strings.ToLower(model.ID), "int4") {
				precision = "int4"
			}
			adapter, err := decision.NewJulia2Adapter(decision.Julia2Config{
				PythonPath:   model.RuntimePath,
				ModelDir:     model.Path,
				Precision:    precision,
				CPUThreads:   cfg.Decision.CPUThreads,
				ModelID:      model.ID,
				ModelVersion: model.Version,
			})
			if err != nil {
				return err
			}
			return adapter.Close()
		}
		runtimePath := model.RuntimePath
		if runtimePath == "" {
			runtimePath = cfg.Decision.RuntimePath
		}
		adapter, err := decision.NewJuliaAdapter(decision.JuliaConfig{RuntimePath: runtimePath, ModelPath: model.ModelPath, TokenizerPath: model.TokenizerPath, RuntimeAPIVersion: cfg.Decision.RuntimeAPIVersion, CPUThreads: cfg.Decision.CPUThreads, ModelID: model.ID, ModelVersion: model.Version})
		if err != nil {
			return err
		}
		return adapter.Close()
	})
	if modelManagerErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, fmt.Errorf("initialize local model manager: %w", modelManagerErr)
	}
	localModels.SetActivationHooks(func(ctx context.Context, model modelmanager.Model) error {
		var provider decision.ModelProvider
		var err error
		if strings.EqualFold(model.Adapter, "julia2") {
			precision := "int8"
			if strings.Contains(strings.ToLower(model.Format), "int4") || strings.Contains(strings.ToLower(model.ID), "int4") {
				precision = "int4"
			}
			provider, err = decision.NewJulia2Adapter(decision.Julia2Config{
				PythonPath:   model.RuntimePath,
				ModelDir:     model.Path,
				Precision:    precision,
				CPUThreads:   cfg.Decision.CPUThreads,
				ModelID:      model.ID,
				ModelVersion: model.Version,
			})
		} else {
			runtimePath := model.RuntimePath
			if runtimePath == "" {
				runtimePath = cfg.Decision.RuntimePath
			}
			provider, err = decision.NewJuliaAdapter(decision.JuliaConfig{
				RuntimePath:       runtimePath,
				ModelPath:         model.ModelPath,
				TokenizerPath:     model.TokenizerPath,
				RuntimeAPIVersion: cfg.Decision.RuntimeAPIVersion,
				CPUThreads:        cfg.Decision.CPUThreads,
				ModelID:           model.ID,
				ModelVersion:      model.Version,
			})
		}
		if err != nil {
			return err
		}
		if appRef != nil {
			appRef.cfgMu.Lock()
		}
		previousConfig := cfg.Decision
		cfg.Decision.Enabled = true
		cfg.Decision.ModelID = model.ID
		cfg.Decision.ModelVersion = model.Version
		cfg.Decision.RuntimePath = model.RuntimePath
		cfg.Decision.ModelPath = model.ModelPath
		cfg.Decision.TokenizerPath = model.TokenizerPath
		if err := cfg.SaveRuntimeOverrides(); err != nil {
			cfg.Decision = previousConfig
			if appRef != nil {
				appRef.cfgMu.Unlock()
			}
			_ = provider.Close()
			return err
		}
		if appRef != nil {
			appRef.cfgMu.Unlock()
		}
		oldLocal := decisionRouter.SetLocal(provider)
		if previous, ok := oldLocal.(io.Closer); ok && previous != nil {
			_ = previous.Close()
		}
		decisionService.ReplaceProvider(decisionRouter, true)
		decisionModel = provider
		if appRef != nil {
			appRef.decisionModelMu.Lock()
			appRef.DecisionModel = provider
			appRef.decisionModelMu.Unlock()
		}
		warmupDecisionProvider(provider)
		return nil
	}, func(ctx context.Context) error {
		if appRef != nil {
			appRef.cfgMu.Lock()
		}
		previousConfig := cfg.Decision
		cfg.Decision.Enabled = false
		if err := cfg.SaveRuntimeOverrides(); err != nil {
			cfg.Decision = previousConfig
			if appRef != nil {
				appRef.cfgMu.Unlock()
			}
			return err
		}
		if appRef != nil {
			appRef.cfgMu.Unlock()
		}
		oldLocal := decisionRouter.SetLocal(nil)
		if previous, ok := oldLocal.(io.Closer); ok && previous != nil {
			_ = previous.Close()
		}
		cfEnabled := appRef != nil && appRef.CloudflareDecision != nil && appRef.CloudflareDecision.Status().State != decision.StateDisabled
		decisionService.ReplaceProvider(decisionRouter, cfEnabled)
		decisionModel = nil
		if appRef != nil {
			appRef.decisionModelMu.Lock()
			appRef.DecisionModel = nil
			appRef.decisionModelMu.Unlock()
		}
		return nil
	})
	reg := tools.NewRegistry(cfg.Storage.MaxToolOutputBytes, nil, redactor, store)
	memStore := memory.NewStore(store, llmMgr)
	memStore.SetDecisionService(decisionService)
	gitCli := git.NewClient()
	// Token authentication is restricted to github.com plus the explicitly configured GHES
	// API/OAuth host; tokens are never sent to arbitrary origin hosts.
	ghTrustedHosts := make([]string, 0, 2)
	if h := github.APIHostFromBaseURL(cfg.GitHub.APIBaseURL); h != "" && h != "api.github.com" {
		ghTrustedHosts = append(ghTrustedHosts, h)
	}
	if h := github.APIHostFromBaseURL(cfg.GitHub.OAuthBaseURL); h != "" && h != "github.com" {
		ghTrustedHosts = append(ghTrustedHosts, h)
	}
	gitCli.SetTrustedTokenHosts(ghTrustedHosts)
	ghCli := github.NewClient(cfg.GitHub, redactor)
	projSvc := projects.NewService(store, gitCli, ghCli, cfg.Storage.RepositoriesDir)
	projSvc.SetRestrictLocalPath(true)
	projSvc.SetAllowedRoots(cfg.Execution.AllowedProjectRoots)
	projOps := projects.NewOperations(projSvc, gitCli, nil)
	aprSvc := approvals.NewService(store)
	taskSvc := tasks.NewService(store, aprSvc)
	revStore := review.NewStore(store)
	critic := review.NewCritic(llmMgr, revStore, redactor)
	agentMgr := agents.NewManager(store, cfg.Execution.GenericAgents)
	runner := execution.NewRunner(cfg, taskSvc, aprSvc, projSvc, agentMgr, gitCli, ghCli, logger, redactor)
	runner.SetConfigPath(cfgPath)
	runner.SetCritic(critic)
	runner.SetDecisionReviewObserver(func(ctx context.Context, t tasks.Task, checks []tasks.Check, reviewResult review.StoredReview) {
		if !decisionService.Enabled() {
			return
		}
		var state strings.Builder
		fmt.Fprintf(&state, "Task requirements and acceptance criteria:\n%s\nIndependent checks:\n", strings.Join(append(t.Requirements, t.AcceptanceCriteria...), "\n"))
		for _, check := range checks {
			fmt.Fprintf(&state, "- %s ran=%t passed=%t details=%s\n", check.Name, check.Ran, check.Passed, check.Details)
		}
		fmt.Fprintf(&state, "Critic decision=%s evaluated criteria=%d/%d summary=%s\n", reviewResult.Decision, len(reviewResult.Criteria), len(t.AcceptanceCriteria), reviewResult.Summary)
		for _, criterion := range reviewResult.Criteria {
			fmt.Fprintf(&state, "- %s: %s %s\n", criterion.ID, criterion.Status, criterion.Evidence)
		}
		text := truncateDecisionText(state.String(), 4800)
		if appRef == nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
		defer cancel()
		result, err := appRef.Decide(ctx, "verification_completeness", text, "critic_audit")
		if err != nil {
			logger.Warn(ctx, "critic coverage audit unavailable", "caller", "critic_audit", "error", err.Error())
			return
		}
		logger.Info(ctx, "critic coverage recommendation", "caller", "critic_audit", "model_recommendation", result.Choice, "confidence", result.Confidence, "uncertain", result.Uncertain, "critic_decision", reviewResult.Decision, "checks", len(checks), "reviewed_criteria", len(reviewResult.Criteria), "required_criteria", len(t.AcceptanceCriteria))
	})
	runner.SetNativeExecutorDeps(store, llmMgr)
	attStore := attachments.NewStore(store, cfg.Storage.AttachmentsDir, cfg.Storage.MaxAttachmentBytes)
	attStore.SetStorageQuota(cfg.Storage.DataDir, cfg.Storage.MaxStorageBytes)
	attStore.SetUserStorageRoots(cfg.Storage.RepositoriesDir, cfg.Storage.WorkspacesDir, cfg.Storage.ArtifactsDir)
	quotaFn := func(ctx context.Context, userID string) error {
		c := *cfg
		if appRef != nil {
			c = appRef.currentConfig()
		}
		return store.CheckUserStorageQuota(ctx, c.Storage.AttachmentsDir, c.Storage.RepositoriesDir, c.Storage.WorkspacesDir, c.Storage.ArtifactsDir, userID)
	}
	execSvc, execErr := execruntime.NewService(execruntime.ServiceDeps{
		Config:            cfg,
		ConfigPath:        cfgPath,
		Store:             store,
		Projects:          projSvc,
		Attachments:       attStore,
		Logger:            logger,
		Redactor:          redactor,
		StorageQuotaCheck: quotaFn,
	})
	if execErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, fmt.Errorf("initialize execution runtime: %w", execErr)
	}
	asrProv := speech.NewOpenAIASR(cfg.ASR, redactor)
	convSvc := conversation.NewService(store, llmMgr, reg, logger, redactor, cfg.Execution.MaxAgentLoopIterations, cfg.Execution.LoopTimeoutSeconds)
	convSvc.SetTimezoneResolver(akestimezone.NewConfigResolver(func() string { return cfg.UI.Timezone }))
	readerSvc := reader.New(llmMgr)
	convSvc.SetExecRuntimeHook(execSvc)
	{
		convSvc.SetDecisionContextHook(func(ctx context.Context, in conversation.DecisionContext) conversation.DecisionHints {
			if !decisionService.Enabled() {
				return conversation.DecisionHints{}
			}
			var stateBuf strings.Builder
			stateBuf.WriteString("Current user request:\n")
			stateBuf.WriteString(in.CurrentUserText)
			if in.PreviousUserText != "" {
				stateBuf.WriteString("\nImmediately preceding user turn:\n")
				stateBuf.WriteString(in.PreviousUserText)
			}
			if in.RecentContext != "" {
				stateBuf.WriteString("\nRecent dialogue context:\n")
				stateBuf.WriteString(in.RecentContext)
			}
			if in.PermissionSummary != "" {
				stateBuf.WriteString("\nActive permissions and exclusions:\n")
				stateBuf.WriteString(in.PermissionSummary)
			}
			state := truncateDecisionText(stateBuf.String(), 3200)
			var requests []decision.Request
			reqThresholds := make(map[string]float64, 8)
			for _, profileName := range []string{"request_intent", "request_complexity", "execution_strategy", "tool_required", "tool_routing", "web_search_required"} {
				if profileName == "tool_routing" && len(in.AvailableTools) == 0 {
					continue
				}
				req, reqErr := decision.RequestForProfile(profileName, state, "conversation")
				if reqErr == nil {
					if profileName == "tool_routing" {
						req.State = dynamicToolRoutingState(state, in)
						req.Candidates = dynamicToolRoutingCandidates(in.CurrentUserText, in.AvailableTools)
					}
					requests = append(requests, req)
					reqThresholds[profileName] = req.Threshold
				}
			}
			inferStarted := time.Now()
			inferCtx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
			defer cancel()
			routerStat := decisionRouter.Status()
			decisions, inferErr := decisionService.Decide(inferCtx, requests)
			totalMS := time.Since(inferStarted).Milliseconds()
			if inferErr != nil {
				logger.Warn(ctx, "decision hint batch failed", "caller", "conversation", "error", inferErr.Error())
				return conversation.DecisionHints{
					Diagnostics: &conversation.DecisionDiagnostics{
						Provider:       "none",
						RouterMode:     routerStat.Mode,
						TotalLatencyMS: totalMS,
						FallbackReason: redactor.Redact(inferErr.Error()),
					},
				}
			}
			var hints strings.Builder
			var memoryRequired *bool
			var toolRequired *bool
			var webSearchRequired *bool
			complexity := ""
			intent := ""
			executionStrategy := ""
			routedTool := ""
			unavailableErr := ""
			diag := &conversation.DecisionDiagnostics{
				RouterMode:     routerStat.Mode,
				TotalLatencyMS: totalMS,
				FallbackReason: routerStat.LastFallbackReason,
				Profiles:       make([]conversation.DecisionProfileDiag, 0, len(decisions)),
			}
			for _, result := range decisions {
				if diag.Model == "" && result.ModelID != "" {
					diag.Model = result.ModelID
				}
				if diag.Provider == "" && result.ModelVersion != "" {
					if result.ModelVersion == "cloudflare" {
						diag.Provider = decision.ProviderKindCloud
					} else {
						diag.Provider = decision.ProviderKindLocal
					}
				}
				if result.Fallback != "" && diag.FallbackReason == "" {
					diag.FallbackReason = result.Fallback
				}
				if result.Status == "unavailable" && result.Error != "" && unavailableErr == "" {
					unavailableErr = result.Error
				}
				logger.Info(ctx, "decision recommendation", "caller", "conversation", "profile", result.Profile,
					"profile_version", result.ProfileVersion, "model", result.ModelID, "model_version", result.ModelVersion,
					"recommendation", result.Choice, "confidence", result.Confidence, "status", result.Status,
					"uncertain", result.Uncertain, "duration_ms", result.Duration.Milliseconds(), "fallback", result.Fallback)

				applied := !result.Uncertain && result.Status == "ok" && result.Choice != ""
				ignoredReason := ""
				if applied && result.Profile == "tool_routing" {
					switch result.Choice {
					case "none", "primary_model":
						applied = false
						ignoredReason = "primary_model_keeps_full_tool_registry"
					default:
						available := false
						for _, tool := range in.AvailableTools {
							if tool.Name == result.Choice {
								available = true
								break
							}
						}
						if available {
							routedTool = result.Choice
						} else {
							applied = false
							ignoredReason = "candidate_not_available_this_turn"
						}
					}
				}
				if !applied {
					if ignoredReason != "" {
						// The router deliberately kept the full primary-model fallback.
					} else {
						switch {
						case result.Status == "unavailable":
							ignoredReason = "provider_unavailable"
						case reqThresholds[result.Profile] > 0 && result.Confidence < reqThresholds[result.Profile]:
							ignoredReason = "below_threshold"
						case result.Uncertain:
							ignoredReason = "uncertain"
						default:
							ignoredReason = result.Status
						}
					}
				}
				diag.Profiles = append(diag.Profiles, conversation.DecisionProfileDiag{
					Profile:       result.Profile,
					Result:        result.Choice,
					Confidence:    result.Confidence,
					Threshold:     reqThresholds[result.Profile],
					Status:        result.Status,
					Applied:       applied,
					IgnoredReason: ignoredReason,
					LatencyMS:     result.Duration.Milliseconds(),
					Fallback:      result.Fallback,
				})
				if !applied {
					continue
				}
				if result.Profile == "memory_required" {
					value := result.Choice == "true"
					memoryRequired = &value
				}
				if result.Profile == "request_complexity" {
					complexity = result.Choice
				}
				if result.Profile == "request_intent" {
					intent = result.Choice
				}
				if result.Profile == "execution_strategy" {
					executionStrategy = result.Choice
				}
				if result.Profile == "tool_required" {
					val := result.Choice == "true"
					toolRequired = &val
				}
				if result.Profile == "web_search_required" {
					val := result.Choice == "true"
					webSearchRequired = &val
				}
				fmt.Fprintf(&hints, "- %s: %s (confidence %.2f)\n", result.Profile, result.Choice, result.Confidence)
			}
			if unavailableErr != "" {
				logger.Warn(ctx, "decision hint batch unavailable", "caller", "conversation", "error", unavailableErr)
				if diag.FallbackReason == "" {
					diag.FallbackReason = redactor.Redact(unavailableErr)
				}
			}
			if diag.Provider == "" {
				diag.Provider = "none"
			}
			return conversation.DecisionHints{
				Text:              strings.TrimSpace(hints.String()),
				MemoryRequired:    memoryRequired,
				Complexity:        complexity,
				Intent:            intent,
				ToolRequired:      toolRequired,
				WebSearchRequired: webSearchRequired,
				ExecutionStrategy: executionStrategy,
				RoutedTool:        routedTool,
				Diagnostics:       diag,
			}
		})
		convSvc.SetResponseVerificationHook(func(ctx context.Context, current, response string) {
			state := "User request:\n" + truncateDecisionText(current, 1500) + "\nDraft response:\n" + truncateDecisionText(response, 3000)
			verifyCtx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
			defer cancel()
			result, err := appRef.Decide(verifyCtx, "response_verification", state, "conversation_quality")
			if err != nil {
				logger.Warn(ctx, "response verification unavailable", "caller", "conversation_quality", "error", err.Error())
				return
			}
			logger.Info(ctx, "response quality recommendation", "caller", "conversation_quality", "recommendation", result.Choice, "confidence", result.Confidence, "uncertain", result.Uncertain, "status", result.Status, "model", result.ModelID, "duration_ms", result.Duration.Milliseconds())
		})
		convSvc.SetDecisionStageHook(func(ctx context.Context, stage, state string, profiles []string) conversation.DecisionHints {
			if !decisionService.Enabled() {
				return conversation.DecisionHints{}
			}
			started := time.Now()
			decideCtx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
			defer cancel()
			requests := make([]decision.Request, 0, len(profiles))
			thresholds := make(map[string]float64, len(profiles))
			for _, name := range profiles {
				req, reqErr := decision.RequestForProfile(name, state, "conversation_"+stage)
				if reqErr == nil {
					requests = append(requests, req)
					thresholds[name] = req.Threshold
				}
			}
			results, err := decisionService.Decide(decideCtx, requests)
			elapsed := time.Since(started).Milliseconds()
			diag := &conversation.DecisionDiagnostics{Stage: stage, TotalLatencyMS: elapsed, Provider: "none"}
			if err != nil {
				diag.FallbackReason = redactor.Redact(err.Error())
				return conversation.DecisionHints{Diagnostics: diag}
			}
			var hints strings.Builder
			diag.Profiles = make([]conversation.DecisionProfileDiag, 0, len(results))
			for _, result := range results {
				if diag.Model == "" {
					diag.Model = result.ModelID
				}
				if result.ModelVersion == "cloudflare" {
					diag.Provider = decision.ProviderKindCloud
				} else if result.ModelVersion != "" {
					diag.Provider = decision.ProviderKindLocal
				}
				threshold := thresholds[result.Profile]
				applied := result.Status == "ok" && !result.Uncertain && result.Confidence >= threshold && result.Choice != ""
				ignored := ""
				if !applied {
					ignored = "below_threshold_or_unavailable"
				}
				diag.Profiles = append(diag.Profiles, conversation.DecisionProfileDiag{Profile: result.Profile, Result: result.Choice, Confidence: result.Confidence, Threshold: threshold, Status: result.Status, Applied: applied, IgnoredReason: ignored, LatencyMS: result.Duration.Milliseconds(), Fallback: result.Fallback})
				if applied {
					fmt.Fprintf(&hints, "Latest %s recommendation: %s (confidence %.2f). Treat as advisory; validate against the user's request and existing policy.\n", result.Profile, result.Choice, result.Confidence)
					logger.Info(ctx, "decision recommendation", "caller", "conversation_"+stage, "profile", result.Profile, "model", result.ModelID, "recommendation", result.Choice, "confidence", result.Confidence, "status", result.Status, "applied", true, "duration_ms", result.Duration.Milliseconds())
				}
			}
			return conversation.DecisionHints{Text: strings.TrimSpace(hints.String()), Diagnostics: diag}
		})
	}
	skillStore := skills.NewStore(store)
	convSvc.SetHooks(memStore, projSvc)
	convSvc.SetSkillsHook(skillStore)
	convSvc.SetUserRulesHook(func(ctx context.Context) (string, bool) {
		r, err := provStore.GetUserRules(ctx)
		if err != nil || !r.Enabled || strings.TrimSpace(r.RulesText) == "" {
			return "", false
		}
		return r.RulesText, true
	})
	sched := scheduler.New(store, func(ctx context.Context, job scheduler.Job) (scheduler.Result, error) {
		owner, err := userStore.GetByID(ctx, job.UserID)
		if err != nil || owner.Status != domain.UserStatusActive {
			return scheduler.Result{}, fmt.Errorf("automation owner is unavailable")
		}
		ctx = tools.WithDirectUserIntent(ctx, false)
		if job.Kind == "task_draft" {
			draft, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
				ProjectID:   job.ProjectID,
				Title:       "[Scheduled] " + job.Name,
				Description: job.Prompt,
			})
			return scheduler.Result{ID: draft.ID, Kind: job.Kind}, err
		}
		conv, err := convSvc.CreateConversation(ctx, job.ProjectID, "[Scheduled] "+job.Name, "en")
		if err != nil {
			return scheduler.Result{}, err
		}
		msg, err := convSvc.RunTurn(ctx, conv.ID, job.Prompt, nil)
		return scheduler.Result{ID: conv.ID, Kind: job.Kind, Summary: msg.Content}, err
	})
	sched.SetTimezoneResolver(akestimezone.NewConfigResolver(func() string { return cfg.UI.Timezone }))
	sched.SetErrorRedactor(redactor.Redact)
	sched.SetErrorReporter(func(ctx context.Context, err error) {
		logger.Error(ctx, "automation worker failed", "error", err.Error())
	})

	// Register all internal tools
	bridgeMgr := hybrid.NewBridgeManager(store, redactor)
	termDir := filepath.Join(cfg.Storage.WorkspacesDir, "terminal")
	termActions := terminal.NewActionStore(store.DB(), termDir)
	convSvc.SetTerminalActionStore(termActions)

	policyStore := policy.NewStore(store.DB())
	policyExtraRoots := append([]string{}, cfg.Execution.AllowedProjectRoots...)
	policyExtraRoots = append(policyExtraRoots, filepath.Join(cfg.Storage.RepositoriesDir)) // user repo root parents are checked per-user
	policySvc := policy.NewService(policy.Config{Mode: policy.Mode(cfg.Policy.EffectiveMode()), TrustedRoots: append(append([]string{}, cfg.Policy.TrustedRoots...), cfg.Execution.AllowedProjectRoots...), DeniedRoots: cfg.Policy.DeniedRoots, AllowUnrestricted: cfg.Policy.AllowUnrestricted}, policyStore)
	_ = policyExtraRoots
	for _, err := range []error{
		memory.RegisterTools(reg, memStore),
		skills.RegisterTools(reg, skillStore),
		conversation.RegisterTools(reg, convSvc),
		conversation.RegisterSubagentTool(reg, convSvc),
		scheduler.RegisterTools(reg, sched),
		projects.RegisterTools(reg, projSvc, gitCli, ghCli),
		tasks.RegisterTools(reg, taskSvc, func(ctx context.Context, taskID string) (any, error) {
			return revStore.ListByTask(ctx, taskID)
		}),
		agents.RegisterTools(reg, agentMgr),
		agents.RegisterStatusTool(reg, agentMgr, store, cfg.Storage.DataDir),
		webtools.RegisterTools(reg),
		capabilities.Register(reg),
		policy.RegisterTools(reg, func() *policy.Service {
			if appRef != nil {
				return appRef.Policy
			}
			return policySvc
		}),
		hosttools.RegisterTools(reg, cfg.Storage.RepositoriesDir, func() []string {
			if appRef != nil {
				c := appRef.currentConfig()
				return append(append([]string{}, c.Execution.AllowedProjectRoots...), c.Policy.TrustedRoots...)
			}
			return append(append([]string{}, cfg.Execution.AllowedProjectRoots...), cfg.Policy.TrustedRoots...)
		}, func() *policy.Service {
			if appRef != nil {
				return appRef.Policy
			}
			return policySvc
		}, akestimezone.NewConfigResolver(func() string {
			if appRef != nil {
				return appRef.currentConfig().UI.Timezone
			}
			return cfg.UI.Timezone
		})),
		hosttools.RegisterDiagnostics(reg, store, cfg.Storage.DataDir, filepath.Join(cfg.Storage.LogsDir, "akes.log"), cfg.Server.ListenAddr),
		hosttools.RegisterVolumes(reg),
		hostfs.RegisterTools(reg, func() *policy.Service {
			if appRef != nil {
				return appRef.Policy
			}
			return policySvc
		}, termActions),
		terminal.RegisterTools(reg, termDir, cfg.Execution.TerminalAccessMode, func() *policy.Service {
			if appRef != nil {
				return appRef.Policy
			}
			return policySvc
		}),
		execruntime.RegisterTools(reg, execSvc),
		hybrid.RegisterTools(reg, bridgeMgr),
		terminal.RegisterConversationFileTools(reg, termActions, func(ctx context.Context, state string) (terminal.FileScopeDecision, error) {
			if decisionService == nil || !decisionService.Enabled() {
				return terminal.FileScopeDecision{Status: "unavailable", Choice: "fallback_policy"}, nil
			}
			state = redactor.Redact(state)
			requests := make([]decision.Request, 0, 2)
			for _, name := range []string{"action_risk", "approval_recommendation"} {
				req, err := decision.RequestForProfile(name, state, "file_scope_prepare")
				if err != nil {
					return terminal.FileScopeDecision{}, err
				}
				requests = append(requests, req)
			}
			started := time.Now()
			guardCtx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
			defer cancel()
			results, err := decisionService.Decide(guardCtx, requests)
			elapsed := time.Since(started).Milliseconds()
			if err != nil {
				return terminal.FileScopeDecision{Status: "unavailable", Choice: "fallback_policy", LatencyMS: elapsed}, err
			}
			combined := terminal.FileScopeDecision{Status: "ok", Choice: "allow", LatencyMS: elapsed}
			for _, result := range results {
				threshold := decision.Profiles[result.Profile].Threshold
				provider := ""
				if result.ModelVersion == "cloudflare" {
					provider = decision.ProviderKindCloud
				} else if result.ModelVersion != "" {
					provider = decision.ProviderKindLocal
				}
				logger.Info(ctx, "file scope decision guard", "caller", "file_scope_prepare", "profile", result.Profile, "recommendation", result.Choice, "confidence", result.Confidence, "threshold", threshold, "status", result.Status, "uncertain", result.Uncertain, "model", result.ModelID, "provider", provider, "latency_ms", result.Duration.Milliseconds())
				accepted := result.Status == "ok" && !result.Uncertain && result.Confidence >= threshold && result.Choice != ""
				combined.Profiles = append(combined.Profiles, terminal.FileScopeProfileResult{Profile: result.Profile, Choice: result.Choice, Confidence: result.Confidence, Threshold: threshold, Status: result.Status, Applied: accepted, Provider: provider, Model: result.ModelID, LatencyMS: result.Duration.Milliseconds()})
				if combined.Model == "" {
					combined.Model, combined.Provider = result.ModelID, provider
				}
				if result.Status != "ok" || result.Uncertain || result.Confidence < threshold {
					if combined.Choice != "deny" && combined.Choice != "require_approval" {
						combined.Status, combined.Choice = "uncertain", "uncertain"
						combined.Confidence, combined.Threshold = result.Confidence, threshold
					}
					continue
				}
				if result.Choice == "deny" {
					combined.Choice, combined.Confidence, combined.Threshold = "deny", result.Confidence, threshold
				}
				if result.Choice == "require_approval" && combined.Choice != "deny" {
					combined.Choice, combined.Confidence, combined.Threshold = "require_approval", result.Confidence, threshold
				}
			}
			return combined, nil
		}),
		terminal.RegisterActionTool(reg, termActions, cfg.Execution.TerminalAccessMode, func(ctx context.Context, command string, args []string, reason string, actual terminal.RiskAssessment) {
			if decisionService == nil || !decisionService.Enabled() {
				return
			}
			state := fmt.Sprintf("Proposed host action: executable=%s arguments=%s reason=%s\nDeterministic policy classification=%s (%s)", filepath.Base(command), redactor.Redact(strings.Join(args, " ")), redactor.Redact(reason), actual.Level, actual.Risks)
			if len(state) > 3000 {
				state = state[:3000]
			}
			req, err := decision.RequestForProfile("action_risk", state, "terminal_request")
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, effectiveDecisionTimeout())
			defer cancel()
			results, err := decisionService.Decide(ctx, []decision.Request{req})
			if err != nil || len(results) != 1 {
				return
			}
			r := results[0]
			logger.Info(ctx, "shadow action-risk recommendation", "caller", "terminal_request", "model", r.ModelID, "model_version", r.ModelVersion, "recommendation", r.Choice, "confidence", r.Confidence, "uncertain", r.Uncertain, "actual_policy_risk", actual.Level, "duration_ms", r.Duration.Milliseconds())
		}),
	} {
		if err != nil {
			_ = store.Close()
			_ = logger.Close()
			return nil, err
		}
	}

	var mcpClients []*mcp.Client
	for _, ms := range cfg.MCP.Servers {
		ro := make(map[string]bool, len(ms.ReadOnlyTools))
		for _, tn := range ms.ReadOnlyTools {
			ro[strings.TrimSpace(tn)] = true
		}
		client, mErr := mcp.NewClient(mcp.ServerConfig{
			Name:              ms.Name,
			URL:               ms.URL,
			Command:           ms.Command,
			Args:              ms.Args,
			Env:               ms.Env,
			Headers:           ms.Headers,
			ReadOnlyTools:     ro,
			AllowLocalNetwork: ms.AllowLocalNetwork,
			Timeout:           time.Duration(ms.TimeoutSeconds) * time.Second,
		})
		if mErr != nil {
			logger.Warn(context.Background(), "mcp client config error", map[string]any{"server": ms.Name, "error": mErr.Error()})
			continue
		}
		mcpClients = append(mcpClients, client)
	}

	var tgGW *gateway.TelegramGateway
	if cfg.Telegram.Enabled {
		token := config.ResolveSecret(cfg.Telegram.BotToken, cfg.Telegram.BotTokenEnv)
		var tgErr error
		tgGW, tgErr = gateway.NewTelegramGateway(gateway.TelegramConfig{
			BotToken:         token,
			BaseURL:          cfg.Telegram.BaseURL,
			AllowedChatUsers: cfg.Telegram.AllowedChatUsers,
		}, func(ctx context.Context, chatID int64, text string) (string, error) {
			title := fmt.Sprintf("Telegram (%d)", chatID)
			var convID string
			if existing, lErr := convSvc.ListConversations(ctx, "", 50); lErr == nil {
				for _, c := range existing {
					if c.Title == title {
						convID = c.ID
						break
					}
				}
			}
			if convID == "" {
				conv, cErr := convSvc.CreateConversation(ctx, "", title, "en")
				if cErr != nil {
					return "", cErr
				}
				convID = conv.ID
			}
			msg, rErr := convSvc.RunTurn(ctx, convID, text, nil)
			if rErr != nil {
				return "", rErr
			}
			return msg.Content, nil
		})
		if tgErr != nil {
			logger.Warn(context.Background(), "telegram gateway disabled due to config error", map[string]any{"error": tgErr.Error()})
			tgGW = nil
		} else {
			tgGW.SetNotificationPairer(sched.PairTelegram)
			sched.ConfigureNotifications(tgGW.SendMessage, cfg.Server.BaseURL)
			tgGW.SetApprovalHandler(func(ctx context.Context, actionID string, approve bool) (string, error) {
				if approve {
					act, aErr := termActions.ApproveAndRun(ctx, actionID)
					if aErr != nil {
						return "", aErr
					}
					return fmt.Sprintf("Approved %s (exit=%d):\n%s", act.ID, act.ExitCode, act.Output), nil
				}
				act, rErr := termActions.Reject(ctx, actionID)
				if rErr != nil {
					return "", rErr
				}
				return fmt.Sprintf("Rejected %s.", act.ID), nil
			})
		}
	} else if token, tokenErr := loadAutomationBotToken(bgCtx, store, vault); tokenErr != nil {
		logger.Warn(bgCtx, "could not load automation notification bot credentials")
	} else if token != "" {
		tgGW, err = gateway.NewTelegramGateway(gateway.TelegramConfig{BotToken: token}, nil)
		if err != nil {
			logger.Warn(bgCtx, "could not initialize automation notification bot")
		} else {
			redactor.AddSecrets(token)
			tgGW.SetNotificationPairer(sched.PairTelegram)
			sched.ConfigureNotifications(tgGW.SendMessage, cfg.Server.BaseURL)
		}
	}

	webSrv, err := web.NewServer(cfg, cfgPath, store, logger)
	if err != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, err
	}
	webSrv.SetTimezoneResolver(akestimezone.NewConfigResolver(func() string { return cfg.UI.Timezone }))
	webSrv.ConfigureDesktopHandoff(cfg.Server.RuntimeMode, cfg.Server.DesktopHandoffToken)
	cfg.Server.DesktopHandoffToken = ""

	app := &Application{
		StartedAt:          time.Now().UTC(),
		Config:             cfg,
		Store:              store,
		Users:              userStore,
		Vault:              vault,
		Providers:          provStore,
		Usage:              usageStore,
		Logger:             logger,
		Redactor:           redactor,
		LLM:                llmMgr,
		Decision:           decisionService,
		DecisionModel:      decisionModel,
		DecisionRouter:     decisionRouter,
		CloudflareDecision: cfProvider,
		CloudflareBudget:   cfBudget,
		LocalModels:        localModels,
		Registry:           reg,
		Memory:             memStore,
		Git:                gitCli,
		GitHub:             ghCli,
		Projects:           projSvc,
		ProjectOps:         projOps,
		Approvals:          aprSvc,
		Tasks:              taskSvc,
		Reviews:            revStore,
		Critic:             critic,
		Agents:             agentMgr,
		Runner:             runner,
		ExecRuntime:        execSvc,
		Hybrid:             bridgeMgr,
		Attachments:        attStore,
		ASR:                asrProv,
		Conversation:       convSvc,
		Reader:             readerSvc,
		Web:                webSrv,
		authStop:           make(chan struct{}),
		authDone:           make(chan struct{}),
		bgCtx:              bgCtx,
		bgCancel:           bgCancel,
	}
	appRef = app
	tokenFn := func(ctx context.Context) string {
		return app.githubTokenForUser(ctx)
	}
	projSvc.SetTokenProvider(tokenFn)
	projOps.SetTokenProvider(tokenFn)
	if decisionModel != nil {
		warmupDecisionProvider(decisionModel)
	}
	convSvc.SetCapabilityPipeline(app.prepareCapabilities)
	convSvc.SetAttachmentResolver(func(ctx context.Context, text string, ids []string) ([]llm.ContentPart, bool, error) {
		if decisionService.Enabled() && strings.TrimSpace(text) != "" && len(ids) > 0 {
			var meta strings.Builder
			for _, id := range ids {
				if att, e := attStore.Get(ctx, id); e == nil {
					fmt.Fprintf(&meta, "\n- name=%s mime=%s kind=%s size=%d", filepath.Base(att.SafeName), att.MimeType, att.Kind, att.SizeBytes)
				}
			}
			state := "Extracted file text (truncated):\n" + truncateDecisionText(text, 3000) + "\nAttachment metadata:" + meta.String()
			if len(state) > 4500 {
				state = state[:4500]
			}
			if result, e := app.Decide(ctx, "file_processing", state, "attachment"); e == nil && !result.Uncertain && result.Status == "ok" {
				text += "\n\n[AKES file-processing hint: " + result.Choice + "]"
				logger.Info(ctx, "file processing recommendation", "caller", "attachment", "profile", result.Profile, "recommendation", result.Choice, "confidence", result.Confidence, "model", result.ModelID, "duration_ms", result.Duration.Milliseconds())
			}
		}
		parts := []llm.ContentPart{{Type: "text", Text: text}}
		hasImages := false
		var fileMeta []string
		for _, id := range ids {
			att, err := attStore.Get(ctx, id)
			if err != nil {
				continue
			}
			fileMeta = append(fileMeta, fmt.Sprintf("%s (id=%s, mime=%s, size=%d)", att.SafeName, att.ID, att.MimeType, att.SizeBytes))
			if att.Kind != "image" {
				continue
			}
			raw, err := attStore.ReadOriginal(att)
			if err != nil {
				continue
			}
			hasImages = true
			parts = append(parts, llm.ContentPart{
				Type:     "image_url",
				ImageURL: &llm.ImageURL{URL: "data:" + att.MimeType + ";base64," + base64.StdEncoding.EncodeToString(raw)},
			})
		}
		if len(fileMeta) > 0 {
			parts[0].Text = strings.TrimSpace(text + "\n\n[Attached files (staged into workspace inputs/ on workspace_create): " + strings.Join(fileMeta, "; ") + "]")
		}
		return parts, hasImages, nil
	})
	convSvc.SetToolFilter(func(ctx context.Context, defs []llm.ToolDefinition) []llm.ToolDefinition {
		localOnly := capabilities.IsLocal(ctx)
		webOn := !localOnly && app.isToolGroupEnabled(ctx, "web")
		hostOn := !localOnly && app.isToolGroupEnabled(ctx, "host")
		execOn := !localOnly && app.currentConfig().Execution.CodeExecutionEnabled()
		if webOn && hostOn && execOn {
			return defs
		}
		out := make([]llm.ToolDefinition, 0, len(defs))
		for _, d := range defs {
			if localOnly {
				switch d.Function.Name {
				case "analyze_image", "analyze_video", "parse_document", "transcribe_audio", "translate_text":
				default:
					continue
				}
			}
			if !webOn && len(d.Function.Name) >= 4 && d.Function.Name[:4] == "web." {
				continue
			}
			if !hostOn && len(d.Function.Name) >= 5 && d.Function.Name[:5] == "host." {
				continue
			}
			if !hostOn && len(d.Function.Name) >= 3 && d.Function.Name[:3] == "fs." {
				continue
			}
			if !execOn {
				switch d.Function.Name {
				case "workspace_create", "file_read", "file_write", "code_execute", "workspace_list":
					continue
				}
			}
			out = append(out, d)
		}
		return out
	})

	provStore.SetLocalAllowlistProvider(func() []string {
		return app.currentConfig().Execution.AllowedLocalEndpoints
	})
	provStore.SetQuotaHook(func(ctx context.Context, userID, connID, status string) {
		_ = usageStore.UpsertQuota(ctx, usage.Quota{
			UserID:       userID,
			ConnectionID: connID,
			WindowName:   "connection_check",
			LimitType:    "provider_quota",
			SourceStatus: status,
		})
	})
	runner.SetUsageStore(usageStore)
	projSvc.SetStorageQuotaCheck(quotaFn)
	runner.SetStorageQuotaCheck(quotaFn)
	llmMgr.SetRoleResolver(app.ResolveRoleSnapshot)
	llmMgr.SetFallbackResolver(app.ResolveRoleFallbacks)
	llmMgr.SetUsageHook(usageHookAdapter{store: usageStore})
	app.Scheduler = sched
	app.Telegram = tgGW
	app.TerminalActions = termActions
	app.Policy = policySvc
	termActions.SetPolicyResolver(func() *policy.Service { return app.Policy })
	projSvc.SetPolicyResolver(func() *policy.Service { return app.Policy })
	app.MCPClients = mcpClients
	_, _ = usageStore.PruneOldEvents(context.Background(), 90)
	app.mountWebRoutes()
	app.startAuthWatcher()
	committed = true
	return app, nil
}

func dynamicToolRoutingState(base string, in conversation.DecisionContext) string {
	var b strings.Builder
	b.WriteString("Current request and dialogue context:\n")
	b.WriteString(base)
	if in.PermissionSummary != "" {
		b.WriteString("\nActive permission scope summary (informational; Go policy remains authoritative):\n")
		b.WriteString(in.PermissionSummary)
	}
	candidates := dynamicToolRoutingCandidates(in.CurrentUserText, in.AvailableTools)
	b.WriteString(fmt.Sprintf("\nRelevant candidates from %d tools available to this turn after access, user settings, and capability filters:\n", len(in.AvailableTools)))
	for _, candidate := range candidates {
		if candidate.ID == "none" || candidate.ID == "primary_model" {
			continue
		}
		fmt.Fprintf(&b, "- %s\n", candidate.Description)
	}
	return truncateDecisionText(b.String(), 3200)
}

func dynamicToolRoutingCandidates(request string, tools []conversation.DecisionTool) []decision.Candidate {
	type rankedTool struct {
		tool  conversation.DecisionTool
		score int
	}
	query := decisionTerms(request)
	intentBoosts := bilingualToolIntentBoosts(request)
	ranked := make([]rankedTool, 0, len(tools))
	for _, tool := range tools {
		name := strings.ReplaceAll(strings.ReplaceAll(tool.Name, ".", " "), "_", " ")
		terms := decisionTerms(name + " " + tool.Description)
		score := intentBoosts[tool.Name]
		for term := range query {
			if terms[term] {
				score += 2
			}
		}
		if defaultPriorityTool(tool.Name) {
			score++
		}
		ranked = append(ranked, rankedTool{tool: tool, score: score})
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	if len(ranked) > 18 {
		ranked = ranked[:18]
	}
	candidates := make([]decision.Candidate, 0, len(ranked)+2)
	candidates = append(candidates, decision.Candidate{ID: "none", Description: "No available tool is appropriate; answer directly or ask a question."})
	candidates = append(candidates, decision.Candidate{ID: "primary_model", Description: "Defer selection to the primary model using the full currently available tool registry."})
	for _, item := range ranked {
		description := item.tool.Name
		if item.tool.Description != "" {
			description += ": " + item.tool.Description
		}
		candidates = append(candidates, decision.Candidate{ID: item.tool.Name, Description: description})
	}
	return candidates
}

func defaultPriorityTool(name string) bool {
	switch name {
	case "web.search", "web.fetch", "memory.search", "conversation.search",
		"project.read_file", "project.list_files", "workspace_create", "code_execute", "host.diagnostics", "host.volumes":
		return true
	default:
		return false
	}
}

func bilingualToolIntentBoosts(request string) map[string]int {
	low := strings.ToLower(request)
	boosts := make(map[string]int)
	add := func(weight int, names ...string) {
		for _, n := range names {
			boosts[n] += weight
		}
	}
	hasAny := func(stems ...string) bool {
		for _, s := range stems {
			if strings.Contains(low, s) {
				return true
			}
		}
		return false
	}
	if hasAny("интернет", "погугли", "найд", "актуальн", "новост", "сайт", "ссылк", "http", "web", "search", "url", "fetch", "google", "latest") {
		add(5, "web.search", "web.fetch")
	}
	if hasAny("памя", "запомн", "вспомн", "предпочт", "раньш", "прошл", "истори", "чат", "диалог", "memory", "remember", "recall", "history") {
		add(5, "memory.search", "memory.save", "conversation.search", "conversation.tool_result")
	}
	if hasAny("файл", "папк", "директор", "репозитор", "проект", "код", "git", "коммит", "read", "file", "repo", "project", "diff") {
		add(4, "project.read_file", "project.list_files", "project.search", "project.git_status", "file.prepare")
	}
	if hasAny("скрипт", "python", "питон", "посчита", "вычисл", "график", "таблиц", "csv", "xlsx", "docx", "pdf", "запуст", "script", "execute", "chart", "analyze") {
		add(5, "workspace_create", "code_execute", "file_write", "file_read", "parse_document")
	}
	if hasAny("сервер", "диагностик", "лог", "память озу", "диск", "cpu", "нагрузк", "health", "diagnostics", "logs", "server") {
		add(5, "host.diagnostics")
	}
	if hasAny("внешн", "съемн", "накопител", "флеш", "том", "external drive", "external storage", "removable", "volume", "usb drive") {
		add(6, "host.volumes")
	}
	return boosts
}

func decisionTerms(text string) map[string]bool {
	terms := make(map[string]bool)
	for _, term := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= 'а' && r <= 'я') && !(r >= '0' && r <= '9')
	}) {
		if len([]rune(term)) >= 3 {
			terms[term] = true
		}
	}
	return terms
}

func truncateDecisionText(text string, limit int) string {
	if len(text) > limit {
		return text[:limit]
	}
	return text
}

// Decide exposes the shared decision service to subsystem adapters without leaking provider details.
func (a *Application) Decide(ctx context.Context, profile, state, caller string) (decision.Decision, error) {
	if a == nil || a.Decision == nil {
		return decision.Decision{Status: "unavailable", Uncertain: true, Fallback: "decision service unavailable"}, nil
	}
	req, err := decision.RequestForProfile(profile, state, caller)
	if err != nil {
		return decision.Decision{}, err
	}
	results, err := a.Decision.Decide(ctx, []decision.Request{req})
	if err != nil {
		return decision.Decision{}, err
	}
	if len(results) != 1 {
		return decision.Decision{}, fmt.Errorf("decision service returned %d results", len(results))
	}
	return results[0], nil
}

func (a *Application) Start(ctx context.Context) error {
	a.startMCPDiscovery(ctx)
	if a.ExecRuntime != nil {
		a.ExecRuntime.Start(ctx)
	}
	if a.Scheduler != nil {
		a.Scheduler.Start(ctx, 30*time.Second)
	}
	if a.Telegram != nil {
		a.Telegram.Start(ctx)
	}
	a.startCatalogRefreshLoop()
	a.startVersionCheckLoop()
	a.startMaintenanceJanitor()
	return a.Runner.Start(ctx)
}

func (a *Application) startMCPDiscovery(parentCtx context.Context) {
	if len(a.MCPClients) == 0 || a.Registry == nil {
		return
	}
	base := a.bgCtx
	if base == nil {
		base = parentCtx
	}
	for _, mc := range a.MCPClients {
		if mc == nil {
			continue
		}
		client := mc
		a.mcpWG.Add(1)
		a.bgWG.Add(1)
		go func() {
			defer a.bgWG.Done()
			defer a.mcpWG.Done()
			defer func() {
				if rec := recover(); rec != nil && a.Logger != nil {
					a.Logger.Error(context.Background(), "mcp startup discovery panic", "error", fmt.Sprintf("%v", rec))
				}
			}()
			initCtx, cancel := context.WithTimeout(base, 10*time.Second)
			defer cancel()
			if n, regErr := mcp.RegisterTools(initCtx, a.Registry, client); regErr != nil && a.Logger != nil {
				a.Logger.Warn(context.Background(), "mcp tool discovery failed", "error", regErr.Error())
			} else if a.Logger != nil {
				a.Logger.Info(context.Background(), "mcp tools registered", "count", n)
			}
		}()
	}
}

// WaitMCP blocks until asynchronous startup MCP tool discovery completes.
func (a *Application) WaitMCP() {
	if a != nil {
		a.mcpWG.Wait()
	}
}

func (a *Application) startMaintenanceJanitor() {
	if a.bgCtx == nil {
		return
	}
	runCleanup := func() {
		defer func() { _ = recover() }()
		cleanCtx, cancel := context.WithTimeout(a.bgCtx, 5*time.Second)
		defer cancel()
		if a.Web != nil && a.Web.Sessions() != nil {
			_ = a.Web.Sessions().PruneExpired(cleanCtx)
		}
		if a.Usage != nil {
			_, _ = a.Usage.PruneOldEvents(cleanCtx, 90)
		}
		if a.Store != nil {
			_, _ = a.Store.DB().ExecContext(cleanCtx, "PRAGMA wal_checkpoint(PASSIVE);")
		}
	}
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		runCleanup()
		tk := time.NewTicker(1 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-a.bgCtx.Done():
				return
			case <-tk.C:
				runCleanup()
			}
		}
	}()
}

func (a *Application) startCatalogRefreshLoop() {
	if a.Providers == nil || a.bgCtx == nil {
		return
	}
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		// Refresh stale or empty catalogs shortly after startup so models are current without waiting 6 hours.
		initTimer := time.NewTimer(15 * time.Second)
		select {
		case <-a.bgCtx.Done():
			initTimer.Stop()
			return
		case <-initTimer.C:
			a.refreshProviderCatalogs(true)
		}
		tk := time.NewTicker(6 * time.Hour)
		defer tk.Stop()
		for {
			select {
			case <-a.bgCtx.Done():
				return
			case <-tk.C:
				a.refreshProviderCatalogs(false)
			}
		}
	}()
}

func (a *Application) refreshProviderCatalogs(onlyStale bool) {
	conns, err := a.Providers.ListAllEnabledConnections(a.bgCtx)
	if err != nil {
		return
	}
	for _, conn := range conns {
		if a.bgCtx.Err() != nil {
			return
		}
		uCtx := domain.WithUser(a.bgCtx, &domain.User{ID: conn.UserID})
		if onlyStale {
			cached, updatedAt := a.cachedProviderCatalogCtx(uCtx, conn.ID)
			if len(cached) > 0 && updatedAt != "" {
				if ts, pErr := time.Parse(time.RFC3339, updatedAt); pErr == nil && time.Since(ts) < 30*time.Minute {
					continue
				}
			}
		}
		rCtx, cancel := context.WithTimeout(uCtx, 15*time.Second)
		if _, catalog, cErr := a.Providers.CheckConnectionCatalog(rCtx, conn.ID); cErr == nil {
			a.cacheProviderCatalogCtx(uCtx, conn.ID, catalog)
		}
		cancel()
	}
}

// timezoneResolver returns the shared effective-zone resolver (ADR-039). It
// reads the live config so settings updates apply without a restart.
func (a *Application) timezoneResolver() akestimezone.Resolver {
	if a == nil || a.Config == nil {
		return akestimezone.UTCResolver()
	}
	return akestimezone.NewConfigResolver(func() string {
		return a.currentConfig().UI.Timezone
	})
}

// timezoneResolution resolves the effective zone and reports resolver errors
// through the application error path instead of silently degrading.
func (a *Application) timezoneResolution(ctx context.Context) akestimezone.Resolution {
	res := a.timezoneResolver().LocationForUser(ctx, domain.UserIDFromContext(ctx))
	if res.Err != nil && a.Logger != nil {
		a.Logger.Error(ctx, "timezone resolution failed", "error", res.Err.Error())
	}
	return res
}

func (a *Application) currentConfig() config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	if a.Config == nil {
		return config.Config{}
	}
	return *a.Config
}

func (a *Application) getASR() *speech.OpenAIASR {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.ASR
}

func (a *Application) startAuthWatcher() {
	type authSnap struct {
		status string
		ver    int
	}
	seen := make(map[string]authSnap)
	load := func() map[string]authSnap {
		qCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rows, err := a.Store.DB().QueryContext(qCtx, `SELECT id, status, auth_version FROM users`)
		if err != nil {
			return nil
		}
		defer rows.Close()
		out := make(map[string]authSnap)
		for rows.Next() {
			var id, st string
			var ver int
			if rows.Scan(&id, &st, &ver) == nil {
				out[id] = authSnap{status: st, ver: ver}
			}
		}
		if rows.Err() != nil {
			return nil
		}
		return out
	}
	if init := load(); init != nil {
		seen = init
	}
	go func() {
		defer close(a.authDone)
		defer func() { _ = recover() }()
		tk := time.NewTicker(2 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-a.authStop:
				return
			case <-tk.C:
				cur := load()
				if cur == nil {
					continue
				}
				for uid := range seen {
					if _, exists := cur[uid]; !exists {
						delete(seen, uid)
					}
				}
				for uid, snap := range cur {
					prev, ok := seen[uid]
					revoked := false
					if !ok {
						if snap.status != string(domain.UserStatusActive) || snap.ver > 1 {
							revoked = true
						}
					} else if snap.ver != prev.ver || (snap.status != string(domain.UserStatusActive) && prev.status == string(domain.UserStatusActive)) {
						revoked = true
					}
					seen[uid] = snap
					if revoked {
						a.Conversation.StopByUser(uid)
						a.Web.CloseUserStreams(uid)
						if snap.status != string(domain.UserStatusActive) {
							cancelCtx, cc := context.WithTimeout(context.Background(), 5*time.Second)
							uCtx := domain.WithUser(cancelCtx, &domain.User{ID: uid})
							if list, err := a.Tasks.List(uCtx, "", "", 200); err == nil {
								for _, t := range list {
									if t.Status == domain.TaskApproved || t.Status == domain.TaskQueued || t.Status == domain.TaskRunning || t.Status == domain.TaskVerifying {
										_ = a.Runner.CancelTask(uCtx, t.ID)
									}
								}
							}
							cc()
						}
					}
				}
			}
		}
	}()
}

func (a *Application) Close() {
	if a.Hybrid != nil {
		a.Hybrid.Close()
	}
	if a.ExecRuntime != nil {
		a.ExecRuntime.Stop()
	}
	if a.Telegram != nil {
		a.Telegram.Stop()
	}
	if a.Scheduler != nil {
		a.Scheduler.Stop()
	}
	for _, mc := range a.MCPClients {
		if mc != nil {
			_ = mc.Close()
		}
	}
	if a.authStop != nil {
		select {
		case <-a.authStop:
		default:
			close(a.authStop)
			<-a.authDone
		}
	}
	if a.bgCancel != nil {
		a.bgCancel()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if a.LocalModels != nil {
		_ = a.LocalModels.Shutdown(shutdownCtx)
	}

	var convErr, runErr error
	doneConv := make(chan struct{})
	doneRun := make(chan struct{})

	go func() {
		defer close(doneConv)
		if a.Conversation != nil {
			convErr = a.Conversation.Shutdown(shutdownCtx)
		}
	}()
	go func() {
		defer close(doneRun)
		if a.Runner != nil {
			runErr = a.Runner.WaitWithTimeout(shutdownCtx)
		}
	}()

	<-doneConv
	<-doneRun
	a.bgWG.Wait()
	a.decisionModelMu.Lock()
	dm := a.DecisionModel
	a.decisionModelMu.Unlock()
	if dm != nil {
		if err := dm.Close(); err != nil && a.Logger != nil {
			a.Logger.Warn(context.Background(), "failed to close local decision model", "error", err.Error())
		}
	}

	if convErr != nil || runErr != nil {
		if a.Logger != nil {
			a.Logger.Warn(context.Background(), "background workers did not finish before shutdown timeout; skipping Store.Close to avoid closing SQLite under active goroutines",
				"conversation_err", convErr,
				"runner_err", runErr,
			)
		}
		if a.Store != nil {
			cpCtx, cpCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = a.Store.CheckpointWAL(cpCtx)
			cpCancel()
		}
	} else if a.Store != nil {
		_ = a.Store.Close()
	}
	if a.Logger != nil {
		_ = a.Logger.Close()
	}
}
