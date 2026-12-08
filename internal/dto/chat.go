package dto

import "encoding/json"

type ChatRequest struct {
	SessionID string          `json:"session_id"`
	Content   string          `json:"content"`
	Profile   *ProfileRequest `json:"profile"`
	// ProjectPath overrides the path stored on the session. Relative paths are
	// resolved against the workspace root; absolute paths must stay inside it.
	ProjectPath string `json:"project_path"`
	// IdempotencyKey replays the first result when a request is retried. The
	// Idempotency-Key header is used when this field is empty.
	IdempotencyKey string `json:"idempotency_key"`
}

// ResumeRequest answers one pending destructive-command approval.
type ResumeRequest struct {
	SessionID  string `json:"session_id"`
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"`
	Comment    string `json:"comment"`
}

// ChatResponse is one non-streaming turn. An interrupted turn carries the
// approval to resume and no message ID or content.
type ChatResponse struct {
	SessionID    string          `json:"session_id"`
	MessageID    string          `json:"message_id,omitempty"`
	Content      string          `json:"content"`
	RenderEvents json.RawMessage `json:"render_events"`
	Interrupted  bool            `json:"interrupted,omitempty"`
	ApprovalID   string          `json:"approval_id,omitempty"`
	CheckpointID string          `json:"checkpoint_id,omitempty"`
	InterruptID  string          `json:"interrupt_id,omitempty"`
	ToolName     string          `json:"tool_name,omitempty"`
	Arguments    string          `json:"arguments,omitempty"`
	Reason       string          `json:"reason,omitempty"`
	// Usage and cost are always present; they stay zero when the turn was not
	// recorded. An interrupted turn reports what it used so far.
	Usage Usage `json:"usage"`
	Cost  Cost  `json:"cost"`
}

type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
	BuiltAt   string `json:"built_at"`
}
