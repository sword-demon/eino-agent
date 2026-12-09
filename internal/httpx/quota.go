package httpx

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
)

// quotaSource is the capability behind GET /api/quota: the conversation
// service exposes its installed gate so the router does not need its own
// wiring. A nil QuotaGate means the quota is disabled.
type quotaSource interface {
	QuotaStatus(ctx context.Context) (conversation.QuotaStatus, error)
}

func (h *handler) quotaStatus(c *gin.Context) {
	source, ok := h.quotaSource(c)
	if !ok {
		return
	}
	status, err := source.QuotaStatus(c.Request.Context())
	if err != nil {
		h.logger.Error("quota status", "error", err, "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}
	c.JSON(http.StatusOK, dto.OK(quotaStatusDTO(status), traceID(c)))
}

// quotaSource resolves the quota capability from the chat service. Every chat
// service is a quota source because the conversation service always implements
// QuotaStatus (a disabled quota returns enabled=false).
func (h *handler) quotaSource(c *gin.Context) (quotaSource, bool) {
	if h.chat == nil {
		h.logger.Error("chat service is not configured", "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return nil, false
	}
	source, ok := h.chat.(quotaSource)
	if !ok {
		h.logger.Error("chat service does not expose quota status", "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return nil, false
	}
	return source, true
}

// quotaStatusDTO converts the conversation-layer status into the wire shape.
func quotaStatusDTO(status conversation.QuotaStatus) *dto.QuotaStatus {
	if !status.Enabled {
		return &dto.QuotaStatus{Enabled: false}
	}
	wire := &dto.QuotaStatus{
		Enabled:         true,
		Period:          status.Period,
		TokenLimit:      status.TokenLimit,
		CostLimitMicros: status.CostLimitMicros,
		ResetAt:         status.ResetAt,
		Observed:        quotaTotalDTO(status.Observed),
		Remaining:       quotaTotalDTO(status.Remaining),
	}
	return wire
}

func quotaTotalDTO(total store.UsageTotals) *dto.QuotaTotal {
	return &dto.QuotaTotal{
		Tokens:     total.TotalTokens,
		CostMicros: total.CostMicros,
		ModelCalls: total.ModelCalls,
	}
}

// quotaExceededDTO converts the gate's error into the wire object attached to
// a rejection envelope.
func quotaExceededDTO(err error) *dto.QuotaExceeded {
	var quotaErr *conversation.QuotaExceededError
	if !errors.As(err, &quotaErr) {
		return nil
	}
	exceeded := &dto.QuotaExceeded{
		Scope:   quotaErr.Scope,
		Period:  quotaErr.Period,
		ResetAt: quotaErr.ResetAt,
	}
	if quotaErr.Token != nil {
		exceeded.Token = &dto.QuotaDimension{Limit: quotaErr.Token.Limit, Observed: quotaErr.Token.Observed}
	}
	if quotaErr.Cost != nil {
		exceeded.Cost = &dto.QuotaDimension{Limit: quotaErr.Cost.Limit, Observed: quotaErr.Cost.Observed}
	}
	return exceeded
}

// quotaRejectionMessage renders the human-readable reason with both numbers,
// so curl users see what was observed against what limit.
func quotaRejectionMessage(err error) string {
	var quotaErr *conversation.QuotaExceededError
	if !errors.As(err, &quotaErr) {
		return "quota exceeded"
	}
	return quotaErr.Error()
}
