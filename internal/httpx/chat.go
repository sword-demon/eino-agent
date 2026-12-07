package httpx

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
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

	output, err := h.chat.Chat(c.Request.Context(), conversation.ChatInput{
		SessionID:   request.SessionID,
		Content:     request.Content,
		Profile:     profileInput(request.Profile),
		ProjectPath: h.workspaceRoot,
	})
	if err != nil {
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

	c.JSON(http.StatusOK, dto.OK(dto.ChatResponse{
		SessionID: output.SessionID,
		MessageID: output.MessageID,
		Content:   output.Content,
	}, traceID(c)))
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
	default:
		return 0, "", false
	}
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
