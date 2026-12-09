package httpx

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
	"eino-agent/internal/tool"
)

func (h *handler) chatHandler(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, h.maxBodyBytes)

	var request dto.ChatRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "invalid request body", traceID(c)))
		return
	}
	if h.chat == nil {
		h.logger.Error("chat service is not configured", "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}
	projectPath, err := h.projectPathFor(request)
	if err != nil {
		if code, message, ok := clientError(err); ok {
			c.JSON(http.StatusOK, dto.Error(code, message, traceID(c)))
			return
		}
		h.logger.Error("resolve project path", "error", err, "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}

	output, err := h.chat.Chat(c.Request.Context(), conversation.ChatInput{
		SessionID:      request.SessionID,
		Content:        request.Content,
		Profile:        profileInput(request.Profile),
		ProjectPath:    projectPath,
		IdempotencyKey: idempotencyKey(c, request),
	})
	if err != nil {
		var quotaErr *conversation.QuotaExceededError
		if errors.As(err, &quotaErr) {
			c.JSON(http.StatusOK, dto.Envelope{
				Code:    dto.CodeTooManyRequests,
				Message: quotaRejectionMessage(err),
				Data:    quotaExceededDTO(err),
				TraceID: traceID(c),
			})
			return
		}
		if code, message, ok := clientError(err); ok {
			c.JSON(http.StatusOK, dto.Error(code, message, traceID(c)))
			return
		}
		// Log the cause but never expose upstream/model details to the client.
		h.logger.Error("chat failed", "error", err, "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}
	if output == nil {
		h.logger.Error("chat returned nil output", "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}

	usage, cost := usageCost(output.Usage)
	c.JSON(http.StatusOK, dto.OK(dto.ChatResponse{
		SessionID:    output.SessionID,
		MessageID:    output.MessageID,
		Content:      output.Content,
		RenderEvents: renderEventsJSON(output.RenderEvents),
		Interrupted:  output.Interrupted,
		ApprovalID:   output.ApprovalID,
		CheckpointID: output.CheckpointID,
		InterruptID:  output.InterruptID,
		ToolName:     output.ToolName,
		Arguments:    output.Arguments,
		Reason:       output.Reason,
		Usage:        usage,
		Cost:         cost,
	}, traceID(c)))
}

// projectPathFor validates the optional project_path override. A brand-new
// session with no override starts at the workspace root; an existing session
// keeps the path already stored on it.
func (h *handler) projectPathFor(request dto.ChatRequest) (string, error) {
	raw := strings.TrimSpace(request.ProjectPath)
	if raw == "" {
		if strings.TrimSpace(request.SessionID) != "" || h.workspace == nil {
			return "", nil
		}
		return h.workspace.Root(), nil
	}
	if h.workspace == nil {
		return "", conversation.ErrProjectPathInvalid
	}
	resolved, err := h.workspace.Resolve("", raw)
	if err != nil {
		if errors.Is(err, tool.ErrOutsideWorkspace) {
			return "", conversation.ErrProjectPathOutside
		}
		return "", conversation.ErrProjectPathInvalid
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", conversation.ErrProjectPathInvalid
	}
	if !info.IsDir() {
		return "", conversation.ErrProjectPathInvalid
	}
	return resolved, nil
}

// renderEventsJSON keeps render_events a JSON array even for a turn that was
// interrupted before any event was recorded.
func renderEventsJSON(raw string) json.RawMessage {
	if trimmed := strings.TrimSpace(raw); trimmed != "" && json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	return json.RawMessage("[]")
}

func clientError(err error) (code int, message string, ok bool) {
	switch {
	case errors.Is(err, conversation.ErrEmptyContent):
		return dto.CodeBadRequest, "content is required", true
	case errors.Is(err, conversation.ErrContentTooLong):
		return dto.CodeBadRequest, "content is too long", true
	case errors.Is(err, conversation.ErrSessionNotFound):
		return dto.CodeBadRequest, "session not found", true
	case errors.Is(err, conversation.ErrSessionForbidden):
		return dto.CodeForbidden, "session does not belong to user", true
	case errors.Is(err, conversation.ErrApprovalNotFound):
		return dto.CodeBadRequest, "approval not found", true
	case errors.Is(err, conversation.ErrApprovalForbidden):
		return dto.CodeForbidden, "approval does not belong to session", true
	case errors.Is(err, conversation.ErrApprovalResolved):
		return dto.CodeBadRequest, "approval is no longer pending", true
	case errors.Is(err, conversation.ErrApprovalNotReady):
		return dto.CodeBadRequest, "approval has no interrupt id", true
	case errors.Is(err, conversation.ErrCheckpointMissing):
		return dto.CodeBadRequest, "approval checkpoint not found", true
	case errors.Is(err, conversation.ErrInvalidDecision):
		return dto.CodeBadRequest, "decision must be approve or reject", true
	case errors.Is(err, conversation.ErrCommentTooLong):
		return dto.CodeBadRequest, "comment is too long", true
	case errors.Is(err, conversation.ErrProjectPathInvalid):
		return dto.CodeBadRequest, "project_path is invalid", true
	case errors.Is(err, conversation.ErrProjectPathOutside):
		return dto.CodeForbidden, "project_path must stay inside the workspace", true
	case errors.Is(err, conversation.ErrIdempotencyMismatch):
		return dto.CodeBadRequest, "idempotency_key was reused with a different request", true
	case errors.Is(err, conversation.ErrIdempotencyKeyTooLong):
		return dto.CodeBadRequest, "idempotency_key is too long", true
	default:
		return 0, "", false
	}
}

// idempotencyKey prefers the JSON field and falls back to the standard header.
func idempotencyKey(c *gin.Context, request dto.ChatRequest) string {
	if key := strings.TrimSpace(request.IdempotencyKey); key != "" {
		return key
	}
	return strings.TrimSpace(c.GetHeader("Idempotency-Key"))
}

func profileInput(request *dto.ProfileRequest) *store.ProfileInput {
	if request == nil {
		return nil
	}
	return &store.ProfileInput{
		UserType:         request.UserType,
		SkillLevel:       request.SkillLevel,
		GoalType:         request.GoalType,
		PurchasedCourses: request.PurchasedCourses,
		CurrentTopic:     request.CurrentTopic,
		CurrentStage:     request.CurrentStage,
	}
}
