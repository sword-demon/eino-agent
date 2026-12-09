package dto

import (
	"encoding/json"
	"time"
)

// QuotaStatus is the GET /api/quota response: the configured budget, what the
// ledger shows for the current window, and what is left. A disabled quota
// marshals to just {enabled: false}.
type QuotaStatus struct {
	Enabled         bool        `json:"enabled"`
	Period          string      `json:"period,omitempty"`
	TokenLimit      int64       `json:"token_limit,omitempty"`
	CostLimitMicros int64       `json:"cost_limit_micros,omitempty"`
	Observed        *QuotaTotal `json:"observed,omitempty"`
	Remaining       *QuotaTotal `json:"remaining,omitempty"`
	ResetAt         *time.Time  `json:"reset_at,omitempty"`
}

// QuotaTotal is one usage total: tokens, priced cost, how many calls.
type QuotaTotal struct {
	Tokens     int64 `json:"tokens"`
	CostMicros int64 `json:"cost_micros"`
	ModelCalls int64 `json:"model_calls"`
}

// QuotaExceeded is the quota object attached to a 429 envelope's data. The
// transport status stays 200 (project convention); code=429 plus this object
// distinguishes a budget rejection from a rate limit.
type QuotaExceeded struct {
	Scope   string          `json:"scope"`
	Period  string          `json:"period"`
	Token   *QuotaDimension `json:"token,omitempty"`
	Cost    *QuotaDimension `json:"cost,omitempty"`
	ResetAt *time.Time      `json:"reset_at,omitempty"`
}

// QuotaDimension is one exceeded dimension: limit and observed.
type QuotaDimension struct {
	Limit    int64 `json:"limit"`
	Observed int64 `json:"observed"`
}

// Usage is the token usage of one turn, message or group.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Cost is the money one turn, message or group cost. Unpriced means at least
// one model call had no price, so AmountMicros only covers the priced ones.
type Cost struct {
	AmountMicros int64  `json:"amount_micros"`
	Currency     string `json:"currency"`
	Unpriced     bool   `json:"unpriced"`
}

// UsageCost pairs usage with cost so every response reports them the same way.
type UsageCost struct {
	Usage Usage `json:"usage"`
	Cost  Cost  `json:"cost"`
}

// TurnUsageRow is one turn of a session. A turn stopped for approval and later
// resumed appears once, with both segments added up.
type TurnUsageRow struct {
	TurnID     string `json:"turn_id"`
	ModelCalls int64  `json:"model_calls"`
	UsageCost
}

// AgentUsageRow is one agent's share of a session.
type AgentUsageRow struct {
	Agent      string `json:"agent"`
	ModelCalls int64  `json:"model_calls"`
	UsageCost
}

// SessionUsageData is the usage and cost of one session.
type SessionUsageData struct {
	SessionID  string `json:"session_id"`
	ModelCalls int64  `json:"model_calls"`
	UsageCost
	Turns  []TurnUsageRow  `json:"turns"`
	Agents []AgentUsageRow `json:"agents"`
}

// CostGroupRow is one group of the cost summary.
type CostGroupRow struct {
	Key           string `json:"key"`
	ModelCalls    int64  `json:"model_calls"`
	UnpricedCalls int64  `json:"unpriced_calls"`
	UsageCost
}

// CostSummaryData is the grouped cost over a time range.
type CostSummaryData struct {
	From          string `json:"from,omitempty"`
	To            string `json:"to,omitempty"`
	GroupBy       string `json:"group_by"`
	ModelCalls    int64  `json:"model_calls"`
	UnpricedCalls int64  `json:"unpriced_calls"`
	UsageCost
	Groups []CostGroupRow `json:"groups"`
}

// TraceItem is one row of the trace list. A resumed turn contributes two traces
// that share one turn id.
type TraceItem struct {
	TraceID    string    `json:"trace_id"`
	TurnID     string    `json:"turn_id"`
	SessionID  string    `json:"session_id"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	DurationMS int64     `json:"duration_ms"`
	Status     string    `json:"status"`
	ModelCalls int64     `json:"model_calls"`
	Cost       Cost      `json:"cost"`
}

type TraceListData struct {
	Items []TraceItem `json:"items"`
}

// SpanItem is one node of a trace's span tree.
type SpanItem struct {
	SpanID       string          `json:"span_id"`
	ParentSpanID string          `json:"parent_span_id"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	Agent        string          `json:"agent,omitempty"`
	Model        string          `json:"model,omitempty"`
	Tool         string          `json:"tool,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	DurationMS   int64           `json:"duration_ms"`
	Status       string          `json:"status"`
	ErrorMessage string          `json:"error_message,omitempty"`
	Attributes   json.RawMessage `json:"attributes"`
	Children     []SpanItem      `json:"children"`
}

// TraceDetailData is one trace as a span tree.
type TraceDetailData struct {
	TraceID   string     `json:"trace_id"`
	TurnID    string     `json:"turn_id"`
	SessionID string     `json:"session_id"`
	Spans     []SpanItem `json:"spans"`
}
