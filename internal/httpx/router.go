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

type Deps struct {
	Chat    ChatService
	Logger  *slog.Logger
	Version string
	Commit  string
	BuiltAt string
}

type handler struct {
	chat    ChatService
	logger  *slog.Logger
	version string
	commit  string
	builtAt string
}

func NewRouter(deps Deps) http.Handler {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	router := gin.New()
	router.Use(requestIDMiddleware(), recoveryMiddleware(logger), accessLogMiddleware(logger))

	h := &handler{
		chat:    deps.Chat,
		logger:  logger,
		version: strings.TrimSpace(deps.Version),
		commit:  strings.TrimSpace(deps.Commit),
		builtAt: strings.TrimSpace(deps.BuiltAt),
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
	c.JSON(http.StatusOK, dto.OK(dto.VersionResponse{
		Version:   h.version,
		Commit:    h.commit,
		GoVersion: runtime.Version(),
		BuiltAt:   h.builtAt,
	}, traceID(c)))
}
