package dto

// SSEEvent is the JSON payload carried in one server-sent event. Type is also
// written to the event: line so clients can dispatch without parsing first.
type SSEEvent struct {
	Type         string `json:"type"`
	AgentName    string `json:"agent_name,omitempty"`
	Status       string `json:"status,omitempty"`
	Stage        string `json:"stage,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Content      string `json:"content,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	CallID       string `json:"call_id,omitempty"`
	Name         string `json:"name,omitempty"`
	Arguments    string `json:"arguments,omitempty"`
	Result       string `json:"result,omitempty"`
	Error        string `json:"error,omitempty"`
	DurationMS   *int64 `json:"duration_ms,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	Code         int    `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	ApprovalID   string `json:"approval_id,omitempty"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
	InterruptID  string `json:"interrupt_id,omitempty"`
	ToolName     string `json:"tool_name,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// Usage and cost ride on done and interrupt; other event types omit them.
	Usage *Usage `json:"usage,omitempty"`
	Cost  *Cost  `json:"cost,omitempty"`
	// Quota rides on error events whose code is 429: the budget rejection
	// details (scope, period, dimension limits vs observed, reset_at).
	Quota *QuotaExceeded `json:"quota,omitempty"`
}
