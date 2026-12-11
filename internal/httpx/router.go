package httpx

import (
	"context"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/auth"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
	"eino-agent/internal/tool"
)

// ChatService is the application capability behind the chat endpoints.
type ChatService interface {
	Chat(ctx context.Context, input conversation.ChatInput) (*conversation.ChatOutput, error)
	ChatStream(ctx context.Context, input conversation.ChatInput, emit conversation.StreamSink) error
	Resume(ctx context.Context, input conversation.ResumeInput, emit conversation.StreamSink) error
}

// SessionService is the application capability behind the session endpoints.
type SessionService interface {
	ListSessions(ctx context.Context, userID string, limit, offset int) (conversation.SessionPage, error)
	GetSession(ctx context.Context, userID, id string) (conversation.Session, error)
	ListMessages(ctx context.Context, userID, id string, limit, offset int) (conversation.MessagePage, error)
	DeleteSession(ctx context.Context, userID, id string) error
}

const (
	defaultMaxBodyBytes int64 = 1 << 20
	defaultSSEHeartbeat       = 15 * time.Second
)

type Deps struct {
	Chat          ChatService
	Sessions      SessionService
	WorkspaceRoot string
	// Workspace validates per-request project paths. When nil the router builds
	// one from WorkspaceRoot with the default limits.
	Workspace    *tool.Workspace
	Logger       *slog.Logger
	Build        dto.BuildInfo
	MaxBodyBytes int64
	SSEHeartbeat time.Duration
	RateLimit    RateLimitOptions
	CORS         CORSOptions
	// Auth enables bearer-token authentication when non-nil. Nil keeps the
	// single-user demo behavior: requests act as conversation.DemoUserID.
	Auth *auth.Verifier
	// Revocations is the token/user revocation lookup consulted after the
	// signature is verified. It is optional only so tests and degraded builds can
	// omit it: cmd/server always wires it, and leaving it nil in production
	// disables revocation entirely.
	Revocations RevocationChecker
	// Recorder is optional; when nil the server still runs, just without traces.
	Recorder *telemetry.Recorder
	// Telemetry serves the usage, cost and trace queries. It is optional; when
	// nil those endpoints report an internal error.
	Telemetry *store.Store
	// RAG mounts the /api/rag/index and /api/rag/status endpoints. When nil
	// those endpoints are not registered at all (404) — main.go always wires
	// it, so the nil case exists only for tests and degraded deployments.
	RAG ragIndexer
	// MCP mounts GET /api/mcp/servers. When nil the endpoint is not
	// registered (404) — the MCP feature is off without configured servers.
	MCP mcpStatuser
	// Skills mounts GET /api/skills. When nil the endpoint is not registered
	// (404) — the skills feature is off without scanned skills.
	Skills skillLister
	// Events mounts POST /api/events/{channel}, the inbound webhook gateway for
	// the event router. When nil the route does not exist (404) — the router
	// feature is off unless router.enabled is set.
	Events http.Handler
	// EventStatus mounts GET /api/events/jobs/{id} and its /stream sibling: the
	// poll and push surfaces for an accepted event. Nil leaves them unmounted.
	EventStatus http.Handler
}

type handler struct {
	chat          ChatService
	sessions      SessionService
	workspaceRoot string
	workspace     *tool.Workspace
	logger        *slog.Logger
	build         dto.BuildInfo
	maxBodyBytes  int64
	sseHeartbeat  time.Duration
	telemetry     *store.Store
	rag           ragIndexer
	mcp           mcpStatuser
	skillsSource  skillLister
}

func NewRouter(deps Deps) (http.Handler, RateLimitUpdater) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxBodyBytes := deps.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = defaultMaxBodyBytes
	}
	sseHeartbeat := deps.SSEHeartbeat
	if sseHeartbeat <= 0 {
		sseHeartbeat = defaultSSEHeartbeat
	}

	router := gin.New()
	router.Use(requestIDMiddleware(deps.Recorder))
	if deps.Recorder != nil {
		router.Use(deps.Recorder.Middleware())
	}
	router.Use(recoveryMiddleware(logger), accessLogMiddleware(logger))
	if len(deps.CORS.AllowedOrigins) > 0 {
		router.Use(corsMiddleware(deps.CORS))
	}
	var ipLimiter, userLimiter *atomicLimiter
	if deps.RateLimit.Enabled {
		ipLimiter = newAtomicLimiter(deps.RateLimit.RPS, deps.RateLimit.Burst)
		router.Use(rateLimitMiddleware(ipLimiter, deps.Recorder))
	}
	if deps.Auth != nil {
		router.Use(authMiddleware(deps.Auth, deps.Revocations, deps.Recorder, logger))
	}
	// The user bucket needs an identity, so it can only sit behind the auth
	// middleware. The IP bucket stays in front of it as the unauthenticated
	// fallback: CORS -> IP bucket -> auth -> user bucket -> handler.
	if deps.RateLimit.Enabled && deps.Auth != nil {
		userRPS, userBurst := deps.RateLimit.userLimits()
		userLimiter = newAtomicLimiter(userRPS, userBurst)
		router.Use(userRateLimitMiddleware(userLimiter, deps.Recorder))
	}

	workspaceRoot := strings.TrimSpace(deps.WorkspaceRoot)
	workspace := deps.Workspace
	if workspace == nil && workspaceRoot != "" {
		built, err := tool.NewWorkspace(workspaceRoot, tool.DefaultLimits())
		if err != nil {
			// Without a workspace no project_path override can be validated; the
			// chat handlers reject one rather than trusting it.
			logger.Warn("workspace unavailable; project_path overrides are rejected", "error", err)
		} else {
			workspace = built
		}
	}

	h := &handler{
		chat:          deps.Chat,
		sessions:      deps.Sessions,
		workspaceRoot: workspaceRoot,
		workspace:     workspace,
		logger:        logger,
		build: dto.BuildInfo{
			Version: strings.TrimSpace(deps.Build.Version),
			Commit:  strings.TrimSpace(deps.Build.Commit),
			BuiltAt: strings.TrimSpace(deps.Build.BuiltAt),
		},
		maxBodyBytes: maxBodyBytes,
		sseHeartbeat: sseHeartbeat,
		telemetry:    deps.Telemetry,
		rag:          deps.RAG,
		mcp:          deps.MCP,
		skillsSource: deps.Skills,
	}
	router.GET("/healthz", h.health)
	router.GET("/api/version", h.versionHandler)
	if deps.Recorder != nil {
		router.GET("/metrics", gin.WrapH(deps.Recorder.MetricsHandler()))
	}
	router.POST("/api/chat", h.chatHandler)
	router.POST("/api/chat/stream", h.chatStreamHandler)
	router.POST("/api/chat/resume", h.chatResumeHandler)
	router.GET("/api/sessions", h.listSessions)
	router.GET("/api/sessions/:id", h.getSession)
	router.GET("/api/sessions/:id/messages", h.listMessages)
	router.GET("/api/sessions/:id/usage", h.sessionUsage)
	router.DELETE("/api/sessions/:id", h.deleteSession)
	router.GET("/api/cost/summary", h.costSummary)
	router.GET("/api/quota", h.quotaStatus)
	router.GET("/api/traces", h.listTraces)
	router.GET("/api/traces/:trace_id", h.traceDetail)
	if deps.RAG != nil {
		router.POST("/api/rag/index", h.ragIndex)
		router.GET("/api/rag/status", h.ragStatus)
	}
	if deps.MCP != nil {
		router.GET("/api/mcp/servers", h.mcpServers)
	}
	if deps.Skills != nil {
		router.GET("/api/skills", h.skills)
	}
	mountEvents(router, deps.Events, deps.EventStatus)
	return router, &rateLimitUpdaterImpl{ip: ipLimiter, user: userLimiter}
}

func (h *handler) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *handler) versionHandler(c *gin.Context) {
	c.JSON(http.StatusOK, dto.OK(dto.BuildInfo{
		Version:   h.build.Version,
		Commit:    h.build.Commit,
		GoVersion: runtime.Version(),
		BuiltAt:   h.build.BuiltAt,
	}, traceID(c)))
}
