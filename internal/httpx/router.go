package httpx

import (
	"context"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
)

// ChatService is the application capability behind the chat endpoints.
type ChatService interface {
	Chat(ctx context.Context, input conversation.ChatInput) (*conversation.ChatOutput, error)
	ChatStream(ctx context.Context, input conversation.ChatInput, emit conversation.StreamSink) error
}

const (
	defaultMaxBodyBytes int64 = 1 << 20
	defaultSSEHeartbeat       = 15 * time.Second
)

type Deps struct {
	Chat         ChatService
	Logger       *slog.Logger
	Build        dto.BuildInfo
	MaxBodyBytes int64
	SSEHeartbeat time.Duration
}

type handler struct {
	chat         ChatService
	logger       *slog.Logger
	build        dto.BuildInfo
	maxBodyBytes int64
	sseHeartbeat time.Duration
}

func NewRouter(deps Deps) http.Handler {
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
	router.Use(requestIDMiddleware(), recoveryMiddleware(logger), accessLogMiddleware(logger))

	h := &handler{
		chat:   deps.Chat,
		logger: logger,
		build: dto.BuildInfo{
			Version: strings.TrimSpace(deps.Build.Version),
			Commit:  strings.TrimSpace(deps.Build.Commit),
			BuiltAt: strings.TrimSpace(deps.Build.BuiltAt),
		},
		maxBodyBytes: maxBodyBytes,
		sseHeartbeat: sseHeartbeat,
	}
	router.GET("/healthz", h.health)
	router.GET("/api/version", h.versionHandler)
	router.POST("/api/chat", h.chatHandler)
	router.POST("/api/chat/stream", h.chatStreamHandler)
	return router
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
