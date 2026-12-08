package httpx

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
)

const (
	defaultSessionLimit = 20
	maxSessionLimit     = 100
	defaultMessageLimit = 50
	maxMessageLimit     = 200
)

func (h *handler) listSessions(c *gin.Context) {
	limit, offset, ok := parsePage(c, defaultSessionLimit, maxSessionLimit)
	if !ok {
		return
	}
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	page, err := h.sessions.ListSessions(c.Request.Context(), conversation.DemoUserID, limit, offset)
	if err != nil {
		h.sessionFailure(c, "list sessions", err)
		return
	}
	items := make([]dto.SessionItem, 0, len(page.Items))
	for _, session := range page.Items {
		items = append(items, sessionItem(session))
	}
	c.JSON(http.StatusOK, dto.OK(dto.SessionListData{
		Items:      items,
		HasMore:    page.HasMore,
		NextOffset: page.NextOffset,
	}, traceID(c)))
}

func (h *handler) getSession(c *gin.Context) {
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	session, err := h.sessions.GetSession(c.Request.Context(), conversation.DemoUserID, c.Param("id"))
	if err != nil {
		h.sessionFailure(c, "get session", err)
		return
	}
	c.JSON(http.StatusOK, dto.OK(sessionItem(*session), traceID(c)))
}

func (h *handler) listMessages(c *gin.Context) {
	limit, offset, ok := parsePage(c, defaultMessageLimit, maxMessageLimit)
	if !ok {
		return
	}
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	page, err := h.sessions.ListMessages(c.Request.Context(), conversation.DemoUserID, c.Param("id"), limit, offset)
	if err != nil {
		h.sessionFailure(c, "list messages", err)
		return
	}
	usage := h.messageUsage(c.Request.Context(), page.Items)
	items := make([]dto.MessageItem, 0, len(page.Items))
	for _, message := range page.Items {
		events := json.RawMessage(message.RenderEvents)
		if len(events) == 0 || !json.Valid(events) {
			events = json.RawMessage("[]")
		}
		item := dto.MessageItem{
			ID:           message.ID,
			Role:         string(message.Role),
			Content:      message.Content,
			RenderEvents: events,
			CreatedAt:    message.CreatedAt,
		}
		// Only assistant messages carry usage; a user turn has no model calls.
		if recorded, ok := usage[message.ID]; ok && message.Role == store.RoleAssistant {
			usageValue, cost := recorded.Usage, recorded.Cost
			item.Usage = &usageValue
			item.Cost = &cost
		}
		items = append(items, item)
	}
	c.JSON(http.StatusOK, dto.OK(dto.MessageListData{
		Items:      items,
		HasMore:    page.HasMore,
		NextOffset: page.NextOffset,
	}, traceID(c)))
}

func (h *handler) deleteSession(c *gin.Context) {
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	id := c.Param("id")
	if err := h.sessions.DeleteSession(c.Request.Context(), conversation.DemoUserID, id); err != nil {
		h.sessionFailure(c, "delete session", err)
		return
	}
	c.JSON(http.StatusOK, dto.OK(gin.H{"id": id, "deleted": true}, traceID(c)))
}

func (h *handler) sessionFailure(c *gin.Context, action string, err error) {
	if err != nil {
		if code, message, ok := clientError(err); ok {
			c.JSON(http.StatusOK, dto.Error(code, message, traceID(c)))
			return
		}
		h.logger.Error(action+" failed", "error", err, "request_id", traceID(c))
	}
	c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
}

func parsePage(c *gin.Context, defaultLimit, maxLimit int) (int, int, bool) {
	limit := defaultLimit
	if raw := c.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 || value > maxLimit {
			c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "invalid limit", traceID(c)))
			return 0, 0, false
		}
		limit = value
	}
	offset := 0
	if raw := c.Query("offset"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 {
			c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "invalid offset", traceID(c)))
			return 0, 0, false
		}
		offset = value
	}
	return limit, offset, true
}

func sessionItem(session store.Session) dto.SessionItem {
	return dto.SessionItem{
		ID:          session.ID,
		Title:       session.Title,
		ProjectPath: session.ProjectPath,
		CreatedAt:   session.CreatedAt,
		UpdatedAt:   session.UpdatedAt,
	}
}
