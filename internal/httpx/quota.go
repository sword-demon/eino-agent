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

// quotaSource is the capability behind GET /api/quota. The conversation
// service always implements it (a disabled quota returns enabled=false), so
// the router type-asserts the chat service it already holds instead of wiring
// a second capability.
type quotaSource interface {
	QuotaStatus(ctx context.Context, userID string) conversation.QuotaStatus
}

func (h *handler) quotaStatus(c *gin.Context) {
	if h.chat == nil {
		h.logger.Error("chat service is not configured", "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
		return
	}
	c.JSON(http.StatusOK, dto.OK(quotaStatusDTO(h.chat.(quotaSource).QuotaStatus(c.Request.Context(), requestUserID(c))), traceID(c)))
}

// quotaStatusDTO converts the conversation-layer status into the wire shape.
func quotaStatusDTO(status conversation.QuotaStatus) *dto.QuotaStatus {
	if !status.Enabled {
		return &dto.QuotaStatus{Enabled: false}
	}
	return &dto.QuotaStatus{
		Enabled:         true,
		Period:          status.Period,
		TokenLimit:      status.TokenLimit,
		CostLimitMicros: status.CostLimitMicros,
		ResetAt:         status.ResetAt,
		Observed:        quotaTotalDTO(status.Observed),
		Remaining:       quotaTotalDTO(status.Remaining),
	}
}

func quotaTotalDTO(total store.UsageTotals) *dto.QuotaTotal {
	return &dto.QuotaTotal{
		Tokens:     total.TotalTokens,
		CostMicros: total.CostMicros,
		ModelCalls: total.ModelCalls,
	}
}

// quotaRejection is the shared shape of a quota rejection on every transport:
// the 429 envelope code, the human-readable reason with both numbers, and the
// structured quota object. ok is false when err is not a quota rejection, so
// chat and stream share one mapping instead of two errors.As cascades.
func quotaRejection(err error) (message string, data *dto.QuotaExceeded, ok bool) {
	var quotaErr *conversation.QuotaExceededError
	if !errors.As(err, &quotaErr) {
		return "", nil, false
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
	return quotaErr.Error(), exceeded, true
}
