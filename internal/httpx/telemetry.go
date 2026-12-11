package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
)

const (
	defaultTraceLimit = 20
	maxTraceLimit     = 100
)

// costGroupBy is the public whitelist of /api/cost/summary groupings. The store
// knows more (turn, trace) but those are internal breakdowns.
var costGroupBy = map[string]bool{"model": true, "agent": true, "session": true}

// currencyOr falls back to the pricing default so the wire never carries an
// empty currency.
func currencyOr(currency string) string {
	if trimmed := strings.TrimSpace(currency); trimmed != "" {
		return trimmed
	}
	return telemetry.DefaultCurrency
}

// usageCost converts the conversation layer's turn usage into the wire shape.
func usageCost(usage conversation.TurnUsage) (dto.Usage, dto.Cost) {
	return dto.Usage{
		PromptTokens:     usage.PromptTokens,
		CachedTokens:     usage.CachedTokens,
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.TotalTokens,
	}, dto.Cost{
		AmountMicros: usage.CostMicros,
		Currency:     currencyOr(usage.Currency),
		Unpriced:     usage.Unpriced,
	}
}

// aggregateUsageCost converts one aggregated row into the wire shape.
func aggregateUsageCost(row store.AggregateRow) dto.UsageCost {
	return dto.UsageCost{
		Usage: dto.Usage{
			PromptTokens:     int(row.PromptTokens),
			CachedTokens:     int(row.CachedTokens),
			CompletionTokens: int(row.CompletionTokens),
			TotalTokens:      int(row.TotalTokens),
		},
		Cost: dto.Cost{
			AmountMicros: row.CostMicros,
			Currency:     currencyOr(row.Currency),
			Unpriced:     row.UnpricedCalls > 0,
		},
	}
}

// requireTelemetry reports whether the telemetry store is wired, writing the
// error response itself when it is not.
func (h *handler) requireTelemetry(c *gin.Context) bool {
	if h.telemetry != nil {
		return true
	}
	h.logger.Error("telemetry store is not configured", "request_id", traceID(c))
	c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
	return false
}

// sessionUsageTarget validates the request and returns the session id, writing
// the error response itself when it cannot.
func (h *handler) sessionUsageTarget(c *gin.Context) (string, bool) {
	if !h.requireTelemetry(c) {
		return "", false
	}
	sessionID := strings.TrimSpace(c.Param("id"))
	if sessionID == "" {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "session id is required", traceID(c)))
		return "", false
	}
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return "", false
	}
	// An unknown session must not look like a session that spent nothing.
	if _, err := h.sessions.GetSession(c.Request.Context(), requestUserID(c), sessionID); err != nil {
		h.sessionFailure(c, "get session", err)
		return "", false
	}
	return sessionID, true
}

func (h *handler) sessionUsage(c *gin.Context) {
	sessionID, ok := h.sessionUsageTarget(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	totals, err := h.telemetry.AggregateModelCalls(ctx, store.AggregateQuery{GroupBy: "session", SessionID: sessionID})
	if err != nil {
		h.sessionFailure(c, "aggregate session usage", err)
		return
	}
	turns, err := h.telemetry.AggregateModelCalls(ctx, store.AggregateQuery{GroupBy: "turn", SessionID: sessionID})
	if err != nil {
		h.sessionFailure(c, "aggregate turn usage", err)
		return
	}
	agents, err := h.telemetry.AggregateModelCalls(ctx, store.AggregateQuery{GroupBy: "agent", SessionID: sessionID})
	if err != nil {
		h.sessionFailure(c, "aggregate agent usage", err)
		return
	}

	data := dto.SessionUsageData{
		SessionID: sessionID,
		Turns:     make([]dto.TurnUsageRow, 0, len(turns)),
		Agents:    make([]dto.AgentUsageRow, 0, len(agents)),
	}
	if len(totals) > 0 {
		data.ModelCalls = totals[0].ModelCalls
		data.UsageCost = aggregateUsageCost(totals[0])
	}
	for _, row := range turns {
		data.Turns = append(data.Turns, dto.TurnUsageRow{
			TurnID:     row.Key,
			ModelCalls: row.ModelCalls,
			UsageCost:  aggregateUsageCost(row),
		})
	}
	for _, row := range agents {
		data.Agents = append(data.Agents, dto.AgentUsageRow{
			Agent:      row.Key,
			ModelCalls: row.ModelCalls,
			UsageCost:  aggregateUsageCost(row),
		})
	}
	c.JSON(http.StatusOK, dto.OK(data, traceID(c)))
}

// costSummaryQuery validates group_by and the optional time window, writing the
// error response itself when they are unusable.
func costSummaryQuery(c *gin.Context) (string, time.Time, time.Time, bool) {
	groupBy := strings.TrimSpace(c.DefaultQuery("group_by", "model"))
	if !costGroupBy[groupBy] {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "invalid group_by", traceID(c)))
		return "", time.Time{}, time.Time{}, false
	}
	from, ok := parseTimeQuery(c, "from")
	if !ok {
		return "", time.Time{}, time.Time{}, false
	}
	to, ok := parseTimeQuery(c, "to")
	if !ok {
		return "", time.Time{}, time.Time{}, false
	}
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "from must not be after to", traceID(c)))
		return "", time.Time{}, time.Time{}, false
	}
	return groupBy, from, to, true
}

// sumRows folds grouped rows into one total plus the per-group wire rows.
func sumRows(rows []store.AggregateRow) (store.AggregateRow, []dto.CostGroupRow) {
	groups := make([]dto.CostGroupRow, 0, len(rows))
	var totals store.AggregateRow
	var currency string
	for _, row := range rows {
		totals.ModelCalls += row.ModelCalls
		totals.PromptTokens += row.PromptTokens
		totals.CachedTokens += row.CachedTokens
		totals.CompletionTokens += row.CompletionTokens
		totals.TotalTokens += row.TotalTokens
		totals.CostMicros += row.CostMicros
		totals.UnpricedCalls += row.UnpricedCalls
		if currency == "" {
			currency = row.Currency
		}
		groups = append(groups, dto.CostGroupRow{
			Key:           row.Key,
			ModelCalls:    row.ModelCalls,
			UnpricedCalls: row.UnpricedCalls,
			UsageCost:     aggregateUsageCost(row),
		})
	}
	totals.Currency = currency
	return totals, groups
}

func (h *handler) costSummary(c *gin.Context) {
	if !h.requireTelemetry(c) {
		return
	}
	groupBy, from, to, ok := costSummaryQuery(c)
	if !ok {
		return
	}
	rows, err := h.telemetry.AggregateModelCalls(c.Request.Context(), store.AggregateQuery{
		GroupBy: groupBy,
		From:    from,
		To:      to,
		UserID:  requestUserID(c),
	})
	if err != nil {
		h.sessionFailure(c, "aggregate cost summary", err)
		return
	}

	totals, groups := sumRows(rows)
	c.JSON(http.StatusOK, dto.OK(dto.CostSummaryData{
		From:          strings.TrimSpace(c.Query("from")),
		To:            strings.TrimSpace(c.Query("to")),
		GroupBy:       groupBy,
		ModelCalls:    totals.ModelCalls,
		UnpricedCalls: totals.UnpricedCalls,
		UsageCost:     aggregateUsageCost(totals),
		Groups:        groups,
	}, traceID(c)))
}

// parseTimeQuery reads an optional RFC3339 timestamp; a malformed one is a
// client error, not an empty filter.
func parseTimeQuery(c *gin.Context, name string) (time.Time, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return time.Time{}, true
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "invalid "+name, traceID(c)))
		return time.Time{}, false
	}
	return value, true
}

func (h *handler) listTraces(c *gin.Context) {
	if !h.requireTelemetry(c) {
		return
	}
	sessionID := strings.TrimSpace(c.Query("session_id"))
	if sessionID == "" {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "session_id is required", traceID(c)))
		return
	}
	limit, _, ok := parsePage(c, defaultTraceLimit, maxTraceLimit)
	if !ok {
		return
	}
	// Traces belong to the session's owner; another user's session must look
	// like any other access violation, not like an empty trace list.
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	if _, err := h.sessions.GetSession(c.Request.Context(), requestUserID(c), sessionID); err != nil {
		h.sessionFailure(c, "get session", err)
		return
	}
	rows, err := h.telemetry.ListTracesBySession(c.Request.Context(), sessionID, limit)
	if err != nil {
		h.sessionFailure(c, "list traces", err)
		return
	}
	items := make([]dto.TraceItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, dto.TraceItem{
			TraceID:    row.TraceID,
			TurnID:     row.TurnID,
			SessionID:  row.SessionID,
			StartedAt:  row.StartedAt,
			EndedAt:    row.EndedAt,
			DurationMS: row.DurationMS,
			Status:     row.Status,
			ModelCalls: row.ModelCalls,
			Cost: dto.Cost{
				AmountMicros: row.CostMicros,
				Currency:     currencyOr(row.Currency),
				Unpriced:     row.UnpricedCalls > 0,
			},
		})
	}
	c.JSON(http.StatusOK, dto.OK(dto.TraceListData{Items: items}, traceID(c)))
}

func (h *handler) traceDetail(c *gin.Context) {
	if !h.requireTelemetry(c) {
		return
	}
	traceIDParam := strings.TrimSpace(c.Param("trace_id"))
	if traceIDParam == "" {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "trace id is required", traceID(c)))
		return
	}
	// Spans are stored under the derived trace ID, which differs from the raw
	// request ID for any ID that is not already 32 hex characters.
	storedID := telemetry.TraceIDFor(traceIDParam)
	spans, err := h.telemetry.ListSpansByTrace(c.Request.Context(), storedID)
	if err != nil {
		h.sessionFailure(c, "list spans", err)
		return
	}
	if len(spans) == 0 {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "trace not found", traceID(c)))
		return
	}
	// The trace carries no user of its own; its session is the owner. A trace
	// the caller cannot see answers exactly like a missing one. Without the
	// session service ownership cannot be proven, so the trace stays hidden.
	if h.sessions == nil {
		h.sessionFailure(c, "session service is not configured", nil)
		return
	}
	if _, err := h.sessions.GetSession(c.Request.Context(), requestUserID(c), spans[0].SessionID); err != nil {
		if errors.Is(err, conversation.ErrSessionForbidden) || errors.Is(err, conversation.ErrSessionNotFound) {
			c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "trace not found", traceID(c)))
			return
		}
		h.sessionFailure(c, "get trace session", err)
		return
	}
	c.JSON(http.StatusOK, dto.OK(dto.TraceDetailData{
		TraceID:   storedID,
		TurnID:    spans[0].TurnID,
		SessionID: spans[0].SessionID,
		Spans:     buildSpanTree(spans),
	}, traceID(c)))
}

// buildSpanTree nests spans under their parents. A span whose parent is missing
// from the batch becomes a root, so a partially persisted trace still renders.
func buildSpanTree(spans []store.Span) []dto.SpanItem {
	items := make(map[string]dto.SpanItem, len(spans))
	children := make(map[string][]string, len(spans))
	roots := make([]string, 0, 1)
	for _, span := range spans {
		items[span.ID] = spanItem(span)
	}
	for _, span := range spans {
		if span.ParentSpanID == nil || strings.TrimSpace(*span.ParentSpanID) == "" {
			roots = append(roots, span.ID)
			continue
		}
		if _, ok := items[*span.ParentSpanID]; !ok {
			roots = append(roots, span.ID)
			continue
		}
		children[*span.ParentSpanID] = append(children[*span.ParentSpanID], span.ID)
	}
	tree := make([]dto.SpanItem, 0, len(roots))
	for _, id := range roots {
		tree = append(tree, attachChildren(items, children, id, make(map[string]bool, len(items))))
	}
	return tree
}

// attachChildren nests one span's descendants. visited stops a corrupt
// parent/child cycle from recursing forever.
func attachChildren(items map[string]dto.SpanItem, children map[string][]string, id string, visited map[string]bool) dto.SpanItem {
	node := items[id]
	node.Children = make([]dto.SpanItem, 0, len(children[id]))
	visited[id] = true
	for _, childID := range children[id] {
		if visited[childID] {
			continue
		}
		node.Children = append(node.Children, attachChildren(items, children, childID, visited))
	}
	return node
}

func spanItem(span store.Span) dto.SpanItem {
	attributes := json.RawMessage(span.Attributes)
	if len(attributes) == 0 || !json.Valid(attributes) {
		attributes = json.RawMessage("{}")
	}
	item := dto.SpanItem{
		SpanID:       span.ID,
		Name:         span.Name,
		Kind:         span.Kind,
		Agent:        span.Agent,
		Model:        span.Model,
		Tool:         span.Tool,
		StartedAt:    span.StartedAt,
		DurationMS:   span.DurationMS,
		Status:       span.Status,
		ErrorMessage: span.ErrorMessage,
		Attributes:   attributes,
		Children:     []dto.SpanItem{},
	}
	if span.ParentSpanID != nil {
		item.ParentSpanID = *span.ParentSpanID
	}
	return item
}

// messageUsage attaches each assistant message's usage in one query. Messages
// without recorded calls (user turns, interrupted turns) stay empty.
func (h *handler) messageUsage(ctx context.Context, messages []conversation.Message) map[string]dto.UsageCost {
	if h.telemetry == nil {
		return nil
	}
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.Role == conversation.RoleAssistant {
			ids = append(ids, message.ID)
		}
	}
	calls, err := h.telemetry.ListModelCallsByMessageIDs(ctx, ids)
	if err != nil {
		// Usage is decoration on the message list; the list itself still serves.
		h.logger.Warn("list message usage", "error", err)
		return nil
	}
	usage := make(map[string]dto.UsageCost, len(calls))
	for messageID, group := range calls {
		usage[messageID] = aggregateUsageCost(store.SumModelCalls(group))
	}
	return usage
}
