package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	einoEmbedding "github.com/cloudwego/eino/components/embedding"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"

	"eino-agent/internal/agent"
	"eino-agent/internal/auth"
	"eino-agent/internal/config"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/mcp"
	"eino-agent/internal/rag"
	"eino-agent/internal/report"
	"eino-agent/internal/router"
	"eino-agent/internal/skill"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
	"eino-agent/internal/tool"
)

var (
	version = "0.1.0"
	commit  = "unknown"
	builtAt = "unknown"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server exited", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	gin.SetMode(gin.ReleaseMode)

	logger, levelVar, err := newLogger(cfg.Logging)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	_ = levelVar // used by hot-reload onChange below

	if len(cfg.Tools.HTTPAllowedHosts) == 0 {
		logger.Warn("http egress allowlist is empty; any public host is allowed")
	}

	st, err := store.Open(cfg.SQLite.Path, cfg.SQLite.BusyTimeout)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			logger.Error("close store", "error", err)
		}
	}()

	// Revocation rows are written by cmd/tokenctl, so a startup sweep is the
	// only maintenance they need (D8). A failure is a warning, not a startup
	// error: an expired row still denies its token, it just lingers.
	if pruned, err := st.PruneRevocations(context.Background(), time.Now().UTC()); err != nil {
		logger.Warn("prune token revocations failed", "error", err)
	} else if pruned > 0 {
		logger.Info("pruned expired token revocations", "rows", pruned)
	}

	var prices *telemetry.PriceTable
	if len(cfg.Pricing.Models) > 0 {
		entries := make([]telemetry.PriceEntry, 0, len(cfg.Pricing.Models))
		for _, model := range cfg.Pricing.Models {
			entries = append(entries, telemetry.PriceEntry{
				Name:           model.Name,
				InputCacheHit:  model.InputCacheHit,
				InputCacheMiss: model.InputCacheMiss,
				Output:         model.Output,
			})
		}
		prices, err = telemetry.NewPriceTable(cfg.Pricing.Currency, cfg.Pricing.Version, entries)
		if err != nil {
			return fmt.Errorf("build price table: %w", err)
		}
	} else {
		logger.Warn("no pricing configured; model calls will be recorded as unpriced")
	}

	recorder, err := telemetry.New(context.Background(), telemetry.Config{
		ServiceName:       cfg.Telemetry.ServiceName,
		ModelName:         cfg.DeepSeek.Model,
		Prices:            prices,
		OTLPTraceEndpoint: cfg.Telemetry.OTLPTraceEndpoint,
	}, st, logger)
	if err != nil {
		return fmt.Errorf("build telemetry recorder: %w", err)
	}
	defer func() {
		if err := recorder.Close(context.Background()); err != nil {
			logger.Error("close telemetry", "error", err)
		}
	}()

	chatModel, err := openai.NewChatModel(context.Background(), &openai.ChatModelConfig{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
		Timeout: cfg.DeepSeek.Timeout,
	})
	if err != nil {
		return fmt.Errorf("build deepseek chat model: %w", err)
	}

	modelOptions, err := modelReliabilityOptions(cfg.DeepSeek, logger)
	if err != nil {
		return err
	}

	toolLimits := tool.Limits{
		ScanMaxDepth:            cfg.Tools.ScanMaxDepth,
		ScanMaxEntries:          cfg.Tools.ScanMaxEntries,
		SearchMaxResults:        cfg.Tools.SearchMaxResults,
		SearchMaxLineRunes:      cfg.Tools.SearchMaxLineChars,
		SearchMaxFileBytes:      cfg.Tools.SearchMaxFileBytes,
		ReadMaxFiles:            cfg.Tools.ReadMaxFiles,
		ReadMaxRunes:            cfg.Tools.ReadMaxChars,
		TerminalTimeoutSeconds:  cfg.Tools.TerminalTimeoutSeconds,
		TerminalMaxOutputRunes:  cfg.Tools.TerminalMaxOutputChars,
		HTTPTimeoutSeconds:      cfg.Tools.HTTPTimeoutSeconds,
		HTTPMaxRequestBodyBytes: cfg.Tools.HTTPMaxRequestBodyBytes,
		HTTPMaxResponseBytes:    cfg.Tools.HTTPMaxResponseBytes,
		HTTPMaxRedirects:        cfg.Tools.HTTPMaxRedirects,
	}
	// The HTTP router validates project_path overrides against the same
	// workspace the tools use.
	workspace, err := tool.NewWorkspace(cfg.Workspace.Root, toolLimits)
	if err != nil {
		return fmt.Errorf("build workspace: %w", err)
	}
	workspaceTools, err := tool.NewWorkspaceTools(cfg.Workspace.Root, toolLimits)
	if err != nil {
		return fmt.Errorf("build workspace tools: %w", err)
	}
	terminalTool, err := tool.NewTerminalTool(cfg.Workspace.Root, toolLimits)
	if err != nil {
		return fmt.Errorf("build terminal tool: %w", err)
	}
	httpTool, err := tool.NewHTTPTool(toolLimits, cfg.Tools.HTTPAllowedHosts...)
	if err != nil {
		return fmt.Errorf("build http tool: %w", err)
	}
	mainTools := make([]einoTool.BaseTool, 0, len(workspaceTools)+4)
	mainTools = append(mainTools, workspaceTools...)
	mainTools = append(mainTools, terminalTool, httpTool)

	// The async layer is built here, before the agent, so the interactive agent
	// can offer async_start: a user must be able to fire a long job and keep
	// talking instead of waiting for the turn to finish. The pool and router it
	// dispatches through are assembled later; the layer is bound to them then,
	// and no job can start before the gateway is reachable.
	var asyncLayer *asyncStack
	if cfg.Router.Enabled {
		asyncLayer = newAsyncStack(logger)
		asyncTools, err := asyncLayer.tools()
		if err != nil {
			return fmt.Errorf("build async tools: %w", err)
		}
		mainTools = append(mainTools, asyncTools...)
	}

	// RAG wiring: without an embedding key the retriever degrades to pure
	// BM25 (explicit, logged — not silent).
	var embedder einoEmbedding.Embedder
	if cfg.Embedding.APIKey != "" {
		embedder, err = rag.NewOpenAIEmbedder(context.Background(), rag.EmbedderOptions{
			BaseURL:   cfg.Embedding.BaseURL,
			APIKey:    cfg.Embedding.APIKey,
			Model:     cfg.Embedding.Model,
			BatchSize: cfg.Embedding.BatchSize,
		})
		if err != nil {
			return fmt.Errorf("build embedding client: %w", err)
		}
		logger.Info("embedding enabled",
			"model", cfg.Embedding.Model,
			"base_url", cfg.Embedding.BaseURL,
			"batch_size", cfg.Embedding.BatchSize,
		)
	} else {
		logger.Info("embedding not configured; RAG degrades to pure BM25")
	}
	ragIndexes := rag.NewBM25Index()
	ragVector := rag.NewVectorIndex()
	ragPipeline, err := rag.NewIndexer(rag.IndexerOptions{
		Store:         st,
		Embedder:      embedder,
		EmbedModel:    cfg.Embedding.Model,
		WorkspaceRoot: cfg.Workspace.Root,
		BM25:          ragIndexes,
		Vector:        ragVector,
		Logger:        logger,
	})
	if err != nil {
		return fmt.Errorf("build rag indexer: %w", err)
	}
	ragPipeline.CheckWorkspaceSwitch(context.Background()) // D5 startup check

	// knowledge_search is the tool-shaped access to retrieval (D6); both
	// sub-agents get it alongside the workspace tools. rag.Retriever satisfies
	// tool.KnowledgeRetriever directly.
	ragStatus := ragPipeline.Status()
	ragRetriever, err := rag.NewRetriever(rag.RetrieverOptions{
		BM25:          ragPipeline.BM25Index(),
		Vector:        ragPipeline.VectorIndex(),
		Embedder:      embedder,
		EmbedModel:    cfg.Embedding.Model,
		Chunks:        ragPipeline.Chunks(),
		ChunkCount:    ragStatus.Chunks,
		IndexedFiles:  ragStatus.IndexedFiles,
		LastIndexedAt: ragStatus.LastIndexedAt,
		Logger:        logger,
	})
	if err != nil {
		return fmt.Errorf("build rag retriever: %w", err)
	}
	knowledgeSearch, err := tool.NewKnowledgeSearchTool(ragRetriever)
	if err != nil {
		return fmt.Errorf("build knowledge_search tool: %w", err)
	}
	// NewWorkspaceTools returns an exact-cap slice, so this append copies;
	// keep it that way if the source slice ever gains spare capacity.
	subAgentTools := append(workspaceTools, knowledgeSearch)

	// MCP wiring (spec D2/D4): connect every enabled server and bridge its
	// tools into the sub-agent toolset. One failing server is a warning, not
	// a startup error — the rest of the system works without it. No
	// configured servers means no manager and the status endpoint is not
	// mounted (the interface must stay a true nil, hence the separate var).
	var mcpStatus httpxDepsMCP
	var mcpManager *mcp.Manager
	var mcpTools []einoTool.BaseTool
	if len(cfg.MCP.Servers) > 0 {
		mcpManager, mcpTools = connectMCPServers(context.Background(), cfg.MCP.Servers, logger)
		if mcpManager != nil {
			defer func() {
				if err := mcpManager.Close(); err != nil {
					logger.Warn("close mcp sessions", "error", err)
				}
			}()
			subAgentTools = append(subAgentTools, mcpTools...)
			mcpStatus = mcpManager
		}
	}

	// Skills wiring (P6): scan workspace skills/ once at startup. No skills
	// means no tool, no prompt section and no endpoint — feature off, zero
	// overhead (the *skill.Registry stays a true nil pointer).
	skills := loadSkills(cfg.Workspace.Root, logger)
	var skillStatus httpxDepsSkills
	if skills != nil {
		skillList := skills.List() // take once; List copies
		readSkill, err := skill.NewSkillTool(skillList, cfg.Tools.ReadMaxChars)
		if err != nil {
			return fmt.Errorf("build read_skill tool: %w", err)
		}
		subAgentTools = append(subAgentTools, readSkill)
		skillStatus = skills
		logger.Info("skills loaded", "count", len(skillList))
	}

	// db_report wiring (P7): a second read-only connection to the same SQLite
	// file. The DB tools go only to the db_report sub-agent (D4); the shared
	// subAgentTools never gain SQL capability.
	reporter, dbReportTools, err := openReport(cfg.SQLite.Path)
	if err != nil {
		return fmt.Errorf("build db report tools: %w", err)
	}
	defer func() {
		if err := reporter.Close(); err != nil {
			logger.Warn("close report database", "error", err)
		}
	}()
	logger.Info("db_report sub-agent enabled")

	mainAgent, err := agent.NewWithSubAgentsAndOptions(context.Background(), chatModel, cfg.Agent.SystemPrompt, cfg.Agent.MaxIterations, mainTools, agent.Options{
		CheckPointStore: st.Checkpoints(),
		ApprovalStore:   st,
		ModelRetry:      modelOptions.ModelRetry,
		ModelFailover:   modelOptions.ModelFailover,
	},
		agent.SubAgent{
			Name:          "repo_analyzer",
			Description:   "分析工作区仓库并输出结构化 Markdown 报告（工具含语义检索 knowledge_search）",
			Instruction:   agent.RepoAnalyzerInstruction + skillSection(skills),
			MaxIterations: cfg.Agent.RepoAnalyzerMaxIterations,
			Tools:         subAgentTools,
		},
		agent.SubAgent{
			Name:          "project_qa",
			Description:   "基于仓库代码回答具体模块、函数或流程的追问（工具含语义检索 knowledge_search）",
			Instruction:   agent.ProjectQAInstruction + skillSection(skills),
			MaxIterations: cfg.Agent.ProjectQAMaxIterations,
			Tools:         subAgentTools,
		},
		agent.SubAgent{
			Name:          "db_report",
			Description:   "查询本服务数据库并生成数据报表（只读 SQL）",
			Instruction:   agent.DBReportInstruction,
			MaxIterations: cfg.Agent.DBReportMaxIterations,
			Tools:         dbReportTools,
		},
	)
	if err != nil {
		return err
	}
	service, err := conversation.New(st, mainAgent, logger, cfg.History.MaxMessages)
	if err != nil {
		return err
	}
	if cfg.Quota.Enabled {
		service.SetQuotaGate(conversation.NewQuotaGate(conversation.QuotaOptions{
			TokenLimit:      cfg.Quota.TokenLimit,
			CostLimitMicros: cfg.Quota.CostLimitMicros,
			Period:          cfg.Quota.Period,
			Usage: func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
				return st.SumModelCallUsage(ctx, store.SumQuery{UserID: userID, From: from, To: to})
			},
			Logger: logger,
		}))
		logger.Info("quota enabled",
			"token_limit", cfg.Quota.TokenLimit,
			"cost_limit_micros", cfg.Quota.CostLimitMicros,
			"period", cfg.Quota.Period,
		)
	}
	var verifier *auth.Verifier
	if cfg.Auth.Enabled {
		var err error
		verifier, err = auth.NewVerifier(cfg.Auth.JWTSecret)
		if err != nil {
			return err
		}
		logger.Info("auth enabled")
	}

	// Event router (front desk). Off by default: while disabled nothing is
	// built and the service behaves exactly as without the feature.
	var eventsHandler, eventStatusHandler http.Handler
	var routerForWatchdog *router.Router
	if cfg.Router.Enabled {
		handler, statusHandler, eventsRouter, closeEvents, err := assembleRouter(
			cfg.Router, logger, chatModel, subAgentTools, asyncLayer,
			routerEmbedder(embedder), cfg.DeepSeek.Model,
		)
		if err != nil {
			return fmt.Errorf("build event router: %w", err)
		}
		defer closeEvents()
		// Asynchronous results belong in the conversation that asked for them,
		// not only in an outbound webhook: the next turn has to be able to read
		// them as history.
		asyncLayer.bindSession(service)
		eventsHandler = handler
		eventStatusHandler = statusHandler
		routerForWatchdog = eventsRouter
	}

	// Hard constraints and their inventory. The catalog is built from what is actually
	// enabled, so it cannot claim a protection the deployment does not have.
	controlCatalog, err := buildControlCatalog(cfg)
	if err != nil {
		return fmt.Errorf("build control catalog: %w", err)
	}
	logControlInventory(controlCatalog, logger)
	if _, err := buildSandboxProfile(cfg.Guard); err != nil {
		return fmt.Errorf("invalid sandbox profile: %w", err)
	}

	// Harness + watchdog: durable session state, device execution and an external
	// control loop. Off unless enabled; nothing here changes the interactive path.
	if cfg.Harness.Enabled {
		stack, err := assembleHarness(cfg.Harness, logger, routerForWatchdog)
		if err != nil {
			return fmt.Errorf("assemble harness: %w", err)
		}
		defer stack.stop()
	}

	router, rateLimitUpdater := httpx.NewRouter(httpx.Deps{
		Chat:          service,
		Sessions:      service,
		WorkspaceRoot: cfg.Workspace.Root,
		Workspace:     workspace,
		Logger:        logger,
		Build: dto.BuildInfo{
			Version: version,
			Commit:  commit,
			BuiltAt: builtAt,
		},
		MaxBodyBytes: cfg.Server.MaxBodyBytes,
		SSEHeartbeat: cfg.Server.SSEHeartbeat,
		RateLimit: httpx.RateLimitOptions{
			Enabled:   cfg.RateLimit.Enabled,
			RPS:       cfg.RateLimit.RPS,
			Burst:     cfg.RateLimit.Burst,
			UserRPS:   cfg.RateLimit.UserRPS,
			UserBurst: cfg.RateLimit.UserBurst,
		},
		CORS: httpx.CORSOptions{
			AllowedOrigins:   cfg.CORS.AllowedOrigins,
			AllowCredentials: cfg.CORS.AllowCredentials,
			MaxAge:           cfg.CORS.MaxAge,
		},
		Auth:        verifier,
		Revocations: st,
		RAG:         ragPipeline,
		MCP:         mcpStatus,
		Skills:      skillStatus,
		Events:      eventsHandler,
		EventStatus: eventStatusHandler,
		Recorder:    recorder,
		Telemetry:   st,
	})

	server := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           router,
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("server listening", "addr", cfg.Server.Addr, "version", version)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// reloadFn is called by both viper's file-watch callback and SIGHUP. It
	// processes each hot-reloadable field and warns about fields that require a
	// full restart instead.
	oldCfg := *cfg
	// quota.period is not hot-reloadable: the window definition must not move
	// under an accumulated budget. Keep the startup value here rather than
	// reading oldCfg, which advances on every reload and would apply a later
	// file edit silently.
	startupQuotaPeriod := cfg.Quota.Period
	// The file watcher and the SIGHUP loop run in different goroutines and can
	// fire at the same time, so reloads are serialised: oldCfg and the ordered
	// apply steps assume one reload at a time.
	var reloadMu sync.Mutex
	reloadFn := func(newCfg *config.Config) {
		reloadMu.Lock()
		defer reloadMu.Unlock()
		// Fields that cannot be hot-reloaded — log a warning and skip.
		for field, changed := range map[string]bool{
			"sqlite.path":     newCfg.SQLite.Path != oldCfg.SQLite.Path,
			"server.addr":     newCfg.Server.Addr != oldCfg.Server.Addr,
			"auth.enabled":    newCfg.Auth.Enabled != oldCfg.Auth.Enabled,
			"auth.jwt_secret": newCfg.Auth.JWTSecret != oldCfg.Auth.JWTSecret,
			"cors":            fmt.Sprintf("%v", newCfg.CORS) != fmt.Sprintf("%v", oldCfg.CORS),
			"workspace.root":  newCfg.Workspace.Root != oldCfg.Workspace.Root,
		} {
			if changed {
				logger.Warn("config field requires restart; skipped", "field", field)
			}
		}
		// Logging level (hot-reloadable, no new goroutine).
		if newCfg.Logging.Level != oldCfg.Logging.Level {
			if newLevel, err := config.ParseLogLevel(newCfg.Logging.Level); err != nil {
				logger.Warn("config reload: invalid logging.level", "error", err)
			} else {
				levelVar.Set(newLevel)
				logger.Info("config reloaded: logging.level", "level", newCfg.Logging.Level)
			}
		}
		// Rate limit: rates are hot-reloadable; flipping enabled needs a restart
		// because the middleware is installed (or not) at router build time. The
		// warning is independent of the rate update so a batch edit that also
		// touches rates still applies them.
		if newCfg.RateLimit != oldCfg.RateLimit {
			if newCfg.RateLimit.Enabled != oldCfg.RateLimit.Enabled {
				logger.Warn("rate_limit.enabled change requires restart; skipped")
			}
			if rateLimitUpdater != nil {
				switch {
				case newCfg.RateLimit.RPS <= 0 || newCfg.RateLimit.Burst <= 0 ||
					newCfg.RateLimit.UserRPS < 0 || newCfg.RateLimit.UserBurst < 0:
					// A zero bucket would reject everything and a negative user
					// bucket would silently fall back to the IP rate; keep the
					// running values instead of turning a typo into an outage.
					logger.Warn("config reload: invalid rate_limit values; keeping current values",
						"rps", newCfg.RateLimit.RPS, "burst", newCfg.RateLimit.Burst,
						"user_rps", newCfg.RateLimit.UserRPS, "user_burst", newCfg.RateLimit.UserBurst)
				default:
					rateLimitUpdater.Replace(httpx.RateLimitOptions{
						Enabled:   newCfg.RateLimit.Enabled,
						RPS:       newCfg.RateLimit.RPS,
						Burst:     newCfg.RateLimit.Burst,
						UserRPS:   newCfg.RateLimit.UserRPS,
						UserBurst: newCfg.RateLimit.UserBurst,
					})
					logger.Info("config reloaded: rate_limit",
						"rps", newCfg.RateLimit.RPS, "burst", newCfg.RateLimit.Burst,
						"user_rps", newCfg.RateLimit.UserRPS, "user_burst", newCfg.RateLimit.UserBurst)
				}
			}
		}
		// Quota (hot-reloadable, except the window period: switching
		// none<->daily mid-flight would change what "accumulated" means, so it
		// keeps the startup value and warns).
		if fmt.Sprintf("%v", newCfg.Quota) != fmt.Sprintf("%v", oldCfg.Quota) {
			period := startupQuotaPeriod
			if newCfg.Quota.Period != startupQuotaPeriod {
				logger.Warn("quota.period change requires restart; keeping the startup value", "period", period)
			}
			if newCfg.Quota.Enabled {
				service.SetQuotaGate(conversation.NewQuotaGate(conversation.QuotaOptions{
					TokenLimit:      newCfg.Quota.TokenLimit,
					CostLimitMicros: newCfg.Quota.CostLimitMicros,
					Period:          period,
					Usage: func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
						return st.SumModelCallUsage(ctx, store.SumQuery{UserID: userID, From: from, To: to})
					},
					Logger: logger,
				}))
			} else {
				service.SetQuotaGate(nil)
			}
			logger.Info("config reloaded: quota", "enabled", newCfg.Quota.Enabled)
		}
		// Pricing (hot-reloadable).
		if fmt.Sprintf("%v", newCfg.Pricing) != fmt.Sprintf("%v", oldCfg.Pricing) {
			var newPrices *telemetry.PriceTable
			if len(newCfg.Pricing.Models) > 0 {
				entries := make([]telemetry.PriceEntry, 0, len(newCfg.Pricing.Models))
				for _, m := range newCfg.Pricing.Models {
					entries = append(entries, telemetry.PriceEntry{
						Name: m.Name, InputCacheHit: m.InputCacheHit,
						InputCacheMiss: m.InputCacheMiss, Output: m.Output,
					})
				}
				if pt, err := telemetry.NewPriceTable(newCfg.Pricing.Currency, newCfg.Pricing.Version, entries); err != nil {
					logger.Warn("config reload: invalid pricing", "error", err)
				} else {
					newPrices = pt
				}
			}
			recorder.SetPriceTable(newPrices)
			logger.Info("config reloaded: pricing")
		}
		oldCfg = *newCfg
		logger.Info("config reloaded")
	}

	// config.Watch fires onChange on file changes (via viper/fsnotify) and on
	// SIGHUP signals. Both paths share one reload: environment variables keep
	// their startup precedence, so fields they pin cannot be changed from the
	// file (Watch warns about those by name).
	sighupCh := make(chan os.Signal, 1)
	signal.Notify(sighupCh, syscall.SIGHUP)
	defer signal.Stop(sighupCh)

	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go func() {
		if err := config.Watch(watchCtx, reloadFn, sighupCh); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("config watch stopped", "error", err)
		}
	}()

	// Retention prunes once at startup and every 24h. Shutdown cancels the
	// ticker and waits at most a second for an in-flight delete, so a slow prune
	// can never hold the process open or outlive the store.
	retentionCtx, stopRetention := context.WithCancel(ctx)
	retentionDone := make(chan struct{})
	go func() {
		defer close(retentionDone)
		telemetry.NewRetention(st, cfg.Telemetry.RetentionDays, logger).Run(retentionCtx)
	}()
	defer func() {
		stopRetention()
		select {
		case <-retentionDone:
		case <-time.After(time.Second):
			logger.Warn("retention cleaner did not stop in time")
		}
	}()

	select {
	case err := <-serverErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown server: %w", err)
	}
	logger.Info("server stopped")
	return nil
}

// modelReliabilityOptions turns the deepseek config into ADK retry/failover
// configs. Both are off (nil) unless configured, keeping P1 behaviour.
func modelReliabilityOptions(cfg config.DeepSeekConfig, logger *slog.Logger) (agent.Options, error) {
	options := agent.Options{ModelRetry: agent.ModelRetryConfig(cfg.MaxRetries)}
	if options.ModelRetry != nil {
		logger.Info("model retry enabled", "max_retries", cfg.MaxRetries)
	}
	fallbackModel := strings.TrimSpace(cfg.FallbackModel)
	if fallbackModel == "" {
		return options, nil
	}
	baseURL := strings.TrimSpace(cfg.FallbackBaseURL)
	if baseURL == "" {
		baseURL = cfg.BaseURL
	}
	apiKey := strings.TrimSpace(cfg.FallbackAPIKey)
	if apiKey == "" {
		apiKey = cfg.APIKey
	}
	fallback, err := openai.NewChatModel(context.Background(), &openai.ChatModelConfig{
		APIKey:  apiKey,
		BaseURL: baseURL,
		Model:   fallbackModel,
		Timeout: cfg.Timeout,
	})
	if err != nil {
		return options, fmt.Errorf("build fallback chat model: %w", err)
	}
	options.ModelFailover = agent.ModelFailoverConfig(fallback)
	logger.Info("model failover enabled", "fallback_model", fallbackModel)
	return options, nil
}

func newLogger(cfg config.LoggingConfig) (*slog.Logger, *slog.LevelVar, error) {
	level, err := config.ParseLogLevel(cfg.Level)
	if err != nil {
		return nil, nil, err
	}
	levelVar := &slog.LevelVar{}
	levelVar.Set(level)
	options := &slog.HandlerOptions{Level: levelVar}
	var logger *slog.Logger
	if strings.EqualFold(cfg.Format, "json") {
		logger = slog.New(slog.NewJSONHandler(os.Stdout, options))
	} else {
		logger = slog.New(slog.NewTextHandler(os.Stdout, options))
	}
	return logger, levelVar, nil
}

// httpxDepsMCP is the interface httpx.Deps.MCP expects; naming it here keeps
// the typed-nil guard in run() honest — mcpStatus must be a true nil
// interface when the MCP feature is off, otherwise the router mounts the
// status endpoint against a nil manager.
type httpxDepsMCP = interface {
	Status() []mcp.ServerState
}

// httpxDepsSkills is the interface httpx.Deps.Skills expects; same typed-nil
// reasoning as httpxDepsMCP — skillStatus must be a true nil interface when
// no skills loaded, otherwise the router mounts /api/skills against nil.
type httpxDepsSkills = interface {
	List() []skill.Skill
}

// loadSkills scans the workspace skills/ directory once at startup. A missing
// or empty directory is the feature-off state (nil registry); scan errors on
// individual files are already degraded to Warns inside skill.Load.
func loadSkills(workspaceRoot string, logger *slog.Logger) *skill.Registry {
	loaded, err := skill.Load(filepath.Join(workspaceRoot, "skills"), logger)
	if err != nil {
		logger.Warn("skills scan failed; continuing without skills", "error", err)
		return nil
	}
	return skill.NewRegistry(loaded)
}

// skillSection renders the prompt-side skill list; empty for a nil registry
// so the sub-agent instructions stay untouched when the feature is off.
func skillSection(registry *skill.Registry) string {
	if registry == nil {
		return ""
	}
	return skill.Names(registry.List())
}

// openReport opens the read-only reporter and builds the db_report toolset.
// The caller owns the reporter and must close it.
func openReport(dbPath string) (*report.Reporter, []einoTool.BaseTool, error) {
	reporter, err := report.Open(dbPath, report.Options{})
	if err != nil {
		return nil, nil, err
	}
	tools, err := report.NewTools(reporter)
	if err != nil {
		if closeErr := reporter.Close(); closeErr != nil {
			return nil, nil, fmt.Errorf("%w (close reporter: %v)", err, closeErr)
		}
		return nil, nil, err
	}
	base := make([]einoTool.BaseTool, len(tools))
	for i, tool := range tools {
		base[i] = tool
	}
	return reporter, base, nil
}

// connectMCPServers connects every enabled server and bridges its tools.
// Per-server failures (connect or bridge) degrade to a Warn; the surviving
// servers' tools are returned for the agent toolset, along with a manager
// for the status endpoint. A nil manager means nothing connected.
func connectMCPServers(ctx context.Context, servers []config.MCPServerConfig, logger *slog.Logger) (*mcp.Manager, []einoTool.BaseTool) {
	configs := make([]mcp.ServerConfig, 0, len(servers))
	for _, server := range servers {
		if !server.IsEnabled() {
			logger.Info("mcp server disabled by config", "server", server.Name)
			continue
		}
		configs = append(configs, mcp.ServerConfig{
			Name:      server.Name,
			Transport: server.Transport,
			Command:   server.Command,
			Args:      server.Args,
			Env:       server.Env,
			URL:       server.URL,
			Tools:     server.Tools,
		})
	}

	clients := make(map[string]*mcp.Client, len(configs))
	bridged := make(map[string][]string, len(configs))
	var tools []einoTool.BaseTool
	for _, serverCfg := range configs {
		client, err := mcp.NewClient(ctx, serverCfg)
		if err != nil {
			logger.Warn("mcp server connect failed; continuing without it",
				"server", serverCfg.Name, "transport", serverCfg.Transport, "error", err)
			continue
		}
		clients[serverCfg.Name] = client
		serverTools, names, err := mcp.BridgeTools(ctx, client, serverCfg.Tools, logger)
		if err != nil {
			logger.Warn("mcp tool bridging failed; continuing without it",
				"server", serverCfg.Name, "error", err)
			continue
		}
		bridged[serverCfg.Name] = names
		tools = append(tools, serverTools...)
		logger.Info("mcp server connected", "server", serverCfg.Name, "tools", len(serverTools))
	}
	if len(clients) == 0 {
		return nil, nil
	}
	return mcp.NewManager(configs, clients, bridged), tools
}
