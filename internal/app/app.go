package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/agents"
	"github.com/AVP-Dev/akes/internal/approvals"
	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/config"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/execution"
	"github.com/AVP-Dev/akes/internal/gateway"
	"github.com/AVP-Dev/akes/internal/git"
	"github.com/AVP-Dev/akes/internal/github"
	"github.com/AVP-Dev/akes/internal/hosttools"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/mcp"
	"github.com/AVP-Dev/akes/internal/memory"
	"github.com/AVP-Dev/akes/internal/observability"
	"github.com/AVP-Dev/akes/internal/projects"
	"github.com/AVP-Dev/akes/internal/providerhttp"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/review"
	"github.com/AVP-Dev/akes/internal/scheduler"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/skills"
	"github.com/AVP-Dev/akes/internal/speech"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tasks"
	"github.com/AVP-Dev/akes/internal/terminal"
	"github.com/AVP-Dev/akes/internal/tools"
	"github.com/AVP-Dev/akes/internal/usage"
	"github.com/AVP-Dev/akes/internal/users"
	"github.com/AVP-Dev/akes/internal/web"
	"github.com/AVP-Dev/akes/internal/webtools"
)

// Application wires all AKES modular monolith subsystems together.
type Application struct {
	StartedAt       time.Time
	cfgMu           sync.RWMutex
	Config          *config.Config
	Store           *storage.Store
	Users           *users.Store
	Vault           *security.Vault
	Providers       *providers.Store
	Usage           *usage.Store
	Logger          *observability.Logger
	Redactor        *security.Redactor
	LLM             *llm.Manager
	Registry        *tools.Registry
	Memory          *memory.Store
	Git             *git.Client
	GitHub          *github.Client
	Projects        *projects.Service
	Approvals       *approvals.Service
	Tasks           *tasks.Service
	Reviews         *review.Store
	Critic          *review.Critic
	Agents          *agents.Manager
	Runner          *execution.Runner
	Attachments     *attachments.Store
	ASR             *speech.OpenAIASR
	Conversation    *conversation.Service
	Scheduler       *scheduler.Scheduler
	Telegram        *gateway.TelegramGateway
	TerminalActions *terminal.ActionStore
	MCPClients      []*mcp.Client
	Web             *web.Server

	authStop    chan struct{}
	authDone    chan struct{}
	modelsMu    sync.RWMutex
	modelsCache map[string][]string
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
	reg := tools.NewRegistry(cfg.Storage.MaxToolOutputBytes, nil, redactor, store)
	memStore := memory.NewStore(store, llmMgr)
	gitCli := git.NewClient()
	ghCli := github.NewClient(cfg.GitHub, redactor)
	projSvc := projects.NewService(store, gitCli, ghCli, cfg.Storage.RepositoriesDir)
	projSvc.SetRestrictLocalPath(true)
	projSvc.SetAllowedRoots(cfg.Execution.AllowedProjectRoots)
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
	attStore.SetUserStorageRoots(cfg.Storage.RepositoriesDir, cfg.Storage.WorkspacesDir, cfg.Storage.ArtifactsDir)
	asrProv := speech.NewOpenAIASR(cfg.ASR, redactor)
	convSvc := conversation.NewService(store, llmMgr, reg, logger, redactor, cfg.Execution.MaxAgentLoopIterations, cfg.Execution.LoopTimeoutSeconds)
	skillStore := skills.NewStore(store)
	convSvc.SetHooks(memStore, projSvc)
	convSvc.SetSkillsHook(skillStore)
	sched := scheduler.New(store, func(ctx context.Context, job scheduler.Job) error {
		if job.Kind == "task_draft" {
			_, err := taskSvc.CreateDraft(ctx, tasks.DraftInput{
				ProjectID:   job.ProjectID,
				Title:       "[Scheduled] " + job.Name,
				Description: job.Prompt,
			})
			return err
		}
		conv, err := convSvc.CreateConversation(ctx, job.ProjectID, "[Scheduled] "+job.Name, "en")
		if err != nil {
			return err
		}
		_, err = convSvc.RunTurn(ctx, conv.ID, job.Prompt, nil)
		return err
	})

	var appRef *Application
	// Register all internal tools
	termDir := filepath.Join(cfg.Storage.WorkspacesDir, "terminal")
	termActions := terminal.NewActionStore(store.DB(), termDir)
	convSvc.SetTerminalActionStore(termActions)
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
		hosttools.RegisterTools(reg, cfg.Storage.RepositoriesDir, func() []string {
			if appRef != nil {
				return appRef.currentConfig().Execution.AllowedProjectRoots
			}
			return cfg.Execution.AllowedProjectRoots
		}),
		terminal.RegisterTools(reg, termDir, cfg.Execution.TerminalAccessMode),
		terminal.RegisterActionTool(reg, termActions, cfg.Execution.TerminalAccessMode),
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
		initCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if n, regErr := mcp.RegisterTools(initCtx, reg, client); regErr != nil {
			logger.Warn(context.Background(), "mcp tool discovery failed", map[string]any{"server": ms.Name, "error": regErr.Error()})
		} else {
			logger.Info(context.Background(), "mcp tools registered", map[string]any{"server": ms.Name, "count": n})
		}
		cancel()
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
		authStop:     make(chan struct{}),
		authDone:     make(chan struct{}),
	}
	appRef = app
	convSvc.SetCapabilityPipeline(app.prepareCapabilities)
	convSvc.SetAttachmentResolver(func(ctx context.Context, text string, ids []string) ([]llm.ContentPart, bool, error) {
		parts := []llm.ContentPart{{Type: "text", Text: text}}
		hasImages := false
		for _, id := range ids {
			att, err := attStore.Get(ctx, id)
			if err != nil || att.Kind != "image" {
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
		return parts, hasImages, nil
	})
	convSvc.SetToolFilter(func(ctx context.Context, defs []llm.ToolDefinition) []llm.ToolDefinition {
		localOnly := capabilities.IsLocal(ctx)
		webOn := !localOnly && app.isToolGroupEnabled(ctx, "web")
		hostOn := !localOnly && app.isToolGroupEnabled(ctx, "host")
		if webOn && hostOn {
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
	quotaFn := func(ctx context.Context, userID string) error {
		c := app.currentConfig()
		return store.CheckUserStorageQuota(ctx, c.Storage.AttachmentsDir, c.Storage.RepositoriesDir, c.Storage.WorkspacesDir, c.Storage.ArtifactsDir, userID)
	}
	projSvc.SetStorageQuotaCheck(quotaFn)
	runner.SetStorageQuotaCheck(quotaFn)
	llmMgr.SetRoleResolver(app.ResolveRoleSnapshot)
	llmMgr.SetFallbackResolver(app.ResolveRoleFallbacks)
	llmMgr.SetUsageHook(usageHookAdapter{store: usageStore})
	app.Scheduler = sched
	app.Telegram = tgGW
	app.TerminalActions = termActions
	app.MCPClients = mcpClients
	_, _ = usageStore.PruneOldEvents(context.Background(), 90)
	app.mountWebRoutes()
	app.startAuthWatcher()
	return app, nil
}

func (a *Application) Start(ctx context.Context) error {
	if a.Scheduler != nil {
		a.Scheduler.Start(ctx, 30*time.Second)
	}
	if a.Telegram != nil {
		a.Telegram.Start(ctx)
	}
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

func (a *Application) startAuthWatcher() {
	type authSnap struct {
		status string
		ver    int
	}
	seen := make(map[string]authSnap)
	load := func() map[string]authSnap {
		rows, err := a.Store.DB().Query(`SELECT id, status, auth_version FROM users`)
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
		return out
	}
	if init := load(); init != nil {
		seen = init
	}
	go func() {
		defer close(a.authDone)
		tk := time.NewTicker(250 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-a.authStop:
				return
			case <-tk.C:
				cur := load()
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
							uCtx := domain.WithUser(context.Background(), &domain.User{ID: uid})
							if list, err := a.Tasks.List(uCtx, "", "", 200); err == nil {
								for _, t := range list {
									if t.Status == domain.TaskApproved || t.Status == domain.TaskQueued || t.Status == domain.TaskRunning || t.Status == domain.TaskVerifying {
										_ = a.Runner.CancelTask(uCtx, t.ID)
									}
								}
							}
						}
					}
				}
			}
		}
	}()
}

func (a *Application) Close() {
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
