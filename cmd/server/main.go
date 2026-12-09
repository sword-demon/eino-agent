package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	einoEmbedding "github.com/cloudwego/eino/components/embedding"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"

	"eino-agent/internal/agent"
	"eino-agent/internal/config"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/mcp"
	"eino-agent/internal/rag"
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

	logger, err := newLogger(cfg.Logging)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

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
	mainTools := make([]einoTool.BaseTool, 0, len(workspaceTools)+2)
	mainTools = append(mainTools, workspaceTools...)
	mainTools = append(mainTools, terminalTool, httpTool)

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

	// MCP wiring (spec D2/D4): connect every enabled server, bridge its tools
	// into the sub-agent toolset. One failing server is a warning, not a
	// startup error — the rest of the system works without it. No configured
	// servers means this block is skipped entirely (zero overhead).
	var mcpManager *mcp.Manager
	if len(cfg.MCP.Servers) > 0 {
		mcpConfigs := make([]mcp.ServerConfig, 0, len(cfg.MCP.Servers))
		for _, server := range cfg.MCP.Servers {
			if !server.IsEnabled() {
				logger.Info("mcp server disabled by config", "server", server.Name)
				continue
			}
			mcpConfigs = append(mcpConfigs, mcp.ServerConfig{
				Name:      server.Name,
				Transport: server.Transport,
				Command:   server.Command,
				Args:      server.Args,
				Env:       server.Env,
				URL:       server.URL,
			})
		}
		clients := make(map[string]*mcp.Client, len(mcpConfigs))
		bridged := make(map[string][]string, len(mcpConfigs))
		for _, serverCfg := range mcpConfigs {
			client, err := mcp.NewClient(context.Background(), serverCfg)
			if err != nil {
				logger.Warn("mcp server connect failed; continuing without it",
					"server", serverCfg.Name, "transport", serverCfg.Transport, "error", err)
				continue
			}
			clients[serverCfg.Name] = client
			tools, err := mcp.BridgeTools(context.Background(), client, nil, logger)
			if err != nil {
				logger.Warn("mcp tool bridging failed; continuing without it",
					"server", serverCfg.Name, "error", err)
				continue
			}
			prefixed := make([]string, 0, len(tools))
			for _, base := range tools {
				if invokable, ok := base.(einoTool.InvokableTool); ok {
					if info, infoErr := invokable.Info(context.Background()); infoErr == nil {
						prefixed = append(prefixed, info.Name)
					}
				}
			}
			bridged[serverCfg.Name] = prefixed
			subAgentTools = append(subAgentTools, tools...)
			logger.Info("mcp server connected", "server", serverCfg.Name, "tools", len(tools))
		}
		mcpManager = mcp.NewManager(mcpConfigs, clients, bridged)
		defer func() {
			if err := mcpManager.Close(); err != nil {
				logger.Warn("close mcp sessions", "error", err)
			}
		}()
	}

	mainAgent, err := agent.NewWithSubAgentsAndOptions(context.Background(), chatModel, cfg.Agent.SystemPrompt, cfg.Agent.MaxIterations, mainTools, agent.Options{
		CheckPointStore: st.Checkpoints(),
		ApprovalStore:   st,
	},
		agent.SubAgent{
			Name:          "repo_analyzer",
			Description:   "分析工作区仓库并输出结构化 Markdown 报告（工具含语义检索 knowledge_search）",
			Instruction:   agent.RepoAnalyzerInstruction,
			MaxIterations: cfg.Agent.RepoAnalyzerMaxIterations,
			Tools:         subAgentTools,
		},
		agent.SubAgent{
			Name:          "project_qa",
			Description:   "基于仓库代码回答具体模块、函数或流程的追问（工具含语义检索 knowledge_search）",
			Instruction:   agent.ProjectQAInstruction,
			MaxIterations: cfg.Agent.ProjectQAMaxIterations,
			Tools:         subAgentTools,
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
			Usage: func(ctx context.Context, from, to time.Time) (store.UsageTotals, error) {
				return st.SumModelCallUsage(ctx, store.SumQuery{From: from, To: to})
			},
			Logger: logger,
		}))
		logger.Info("quota enabled",
			"token_limit", cfg.Quota.TokenLimit,
			"cost_limit_micros", cfg.Quota.CostLimitMicros,
			"period", cfg.Quota.Period,
		)
	}
	router := httpx.NewRouter(httpx.Deps{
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
			Enabled: cfg.RateLimit.Enabled,
			RPS:     cfg.RateLimit.RPS,
			Burst:   cfg.RateLimit.Burst,
		},
		CORS: httpx.CORSOptions{
			AllowedOrigins:   cfg.CORS.AllowedOrigins,
			AllowCredentials: cfg.CORS.AllowCredentials,
			MaxAge:           cfg.CORS.MaxAge,
		},
		RAG:       ragPipeline,
		MCP:       mcpManager,
		Recorder:  recorder,
		Telemetry: st,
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

func newLogger(cfg config.LoggingConfig) (*slog.Logger, error) {
	level, err := config.ParseLogLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	options := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(cfg.Format, "json") {
		return slog.New(slog.NewJSONHandler(os.Stdout, options)), nil
	}
	return slog.New(slog.NewTextHandler(os.Stdout, options)), nil
}
