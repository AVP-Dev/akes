package app

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/execution"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/speech"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/tools"
	"github.com/AVP-Dev/akes/internal/usage"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
)

// Application wires all AKES modular monolith subsystems together.
type Application struct {
	StartedAt    time.Time
	cfgMu        sync.RWMutex
	Config       *config.Config
	Store        *storage.Store
	Users        *users.Store
	Vault        *security.Vault
	Providers    *providers.Store
	Usage        *usage.Store
	Logger       *observability.Logger
	Redactor     *security.Redactor
	LLM          *llm.Manager
	Registry     *tools.Registry
	Memory       *memory.Store
	Git          *git.Client
	GitHub       *github.Client
	Projects     *projects.Service
	Approvals    *approvals.Service
	Tasks        *tasks.Service
	Reviews      *review.Store
	Critic       *review.Critic
	Agents       *agents.Manager
	Runner       *execution.Runner
	Attachments  *attachments.Store
	ASR          *speech.OpenAIASR
	Conversation *conversation.Service
	Web          *web.Server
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
	vault, vErr := security.OpenOrCreateVault(filepath.Join(cfg.Storage.DataDir, ".akes.master.key"))
	if vErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, vErr
	}
	provStore := providers.NewStore(store, vault, redactor)
	usageStore := usage.NewStore(store)

	userStore := users.NewStore(store)
	if migrated, adminID, mErr := userStore.MigrateSingleUser(context.Background(), cfg); mErr != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, mErr
	} else if migrated {
		store.RecordAudit(context.Background(), "auth", "migrate_single_user", "system", "user", adminID, "ok", nil)
		_ = provStore.MigrateLegacyLLMConfig(context.Background(), adminID, cfg)
	}

	llmMgr := llm.NewManager(cfg.LLM, redactor)
	reg := tools.NewRegistry(cfg.Storage.MaxToolOutputBytes, nil, redactor, store)
	memStore := memory.NewStore(store, llmMgr)
	gitCli := git.NewClient()
	ghCli := github.NewClient(cfg.GitHub, redactor)
	projSvc := projects.NewService(store, gitCli, ghCli, cfg.Storage.RepositoriesDir)
	projSvc.SetRestrictLocalPath(true)
	aprSvc := approvals.NewService(store)
	taskSvc := tasks.NewService(store, aprSvc)
	revStore := review.NewStore(store)
	critic := review.NewCritic(llmMgr, revStore, redactor)
	agentMgr := agents.NewManager(store, cfg.Execution.GenericAgents)
	runner := execution.NewRunner(cfg, taskSvc, aprSvc, projSvc, agentMgr, gitCli, ghCli, logger, redactor)
	runner.SetConfigPath(cfgPath)
	runner.SetCritic(critic)
	runner.SetNativeExecutorDeps(store, llmMgr)
	attStore := attachments.NewStore(store, cfg.Storage.AttachmentsDir, cfg.Storage.MaxAttachmentBytes)
	attStore.SetStorageQuota(cfg.Storage.DataDir, cfg.Storage.MaxStorageBytes)
	asrProv := speech.NewOpenAIASR(cfg.ASR, redactor)
	convSvc := conversation.NewService(store, llmMgr, reg, logger, redactor, cfg.Execution.MaxAgentLoopIterations, cfg.Execution.LoopTimeoutSeconds)
	convSvc.SetHooks(memStore, projSvc, attStore)

	// Register all internal tools
	for _, err := range []error{
		memory.RegisterTools(reg, memStore),
		projects.RegisterTools(reg, projSvc, gitCli, ghCli),
		tasks.RegisterTools(reg, taskSvc, func(ctx context.Context, taskID string) (any, error) {
			return revStore.ListByTask(ctx, taskID)
		}),
		agents.RegisterTools(reg, agentMgr),
	} {
		if err != nil {
			_ = store.Close()
			_ = logger.Close()
			return nil, err
		}
	}

	webSrv, err := web.NewServer(cfg, cfgPath, store, logger)
	if err != nil {
		_ = store.Close()
		_ = logger.Close()
		return nil, err
	}

	app := &Application{
		StartedAt:    time.Now().UTC(),
		Config:       cfg,
		Store:        store,
		Users:        userStore,
		Vault:        vault,
		Providers:    provStore,
		Usage:        usageStore,
		Logger:       logger,
		Redactor:     redactor,
		LLM:          llmMgr,
		Registry:     reg,
		Memory:       memStore,
		Git:          gitCli,
		GitHub:       ghCli,
		Projects:     projSvc,
		Approvals:    aprSvc,
		Tasks:        taskSvc,
		Reviews:      revStore,
		Critic:       critic,
		Agents:       agentMgr,
		Runner:       runner,
		Attachments:  attStore,
		ASR:          asrProv,
		Conversation: convSvc,
		Web:          webSrv,
	}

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
	llmMgr.SetRoleResolver(app.ResolveRoleSnapshot)
	llmMgr.SetUsageHook(usageHookAdapter{store: usageStore})
	_, _ = usageStore.PruneOldEvents(context.Background(), 90)
	app.mountWebRoutes()
	return app, nil
}

func (a *Application) Start(ctx context.Context) error {
	return a.Runner.Start(ctx)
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

func (a *Application) Close() {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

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
