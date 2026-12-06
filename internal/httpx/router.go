package httpx

import (
	"context"
	"log/slog"
	"net/http"
	"runtime"
	"strings"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
)

// ChatService is the application capability behind POST /api/chat.
type ChatService interface {
	Chat(ctx context.Context, input conversation.ChatInput) (*conversation.ChatOutput, error)
}

const defaultMaxBodyBytes int64 = 1 << 20

type Deps struct {
	Chat         ChatService
	Logger       *slog.Logger
	Build        dto.BuildInfo
	MaxBodyBytes int64
}

type handler struct {
	chat         ChatService
	logger       *slog.Logger
	build        dto.BuildInfo
	maxBodyBytes int64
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
	}
	router.GET("/healthz", h.health)
	router.GET("/api/version", h.versionHandler)
	router.POST("/api/chat", h.chatHandler)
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
