package dto

type ChatRequest struct {
	SessionID string          `json:"session_id"`
	Content   string          `json:"content"`
	Profile   *ProfileRequest `json:"profile"`
}

// ResumeRequest answers one pending destructive-command approval.
type ResumeRequest struct {
	SessionID  string `json:"session_id"`
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"`
	Comment    string `json:"comment"`
}

type ChatResponse struct {
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id"`
	Content   string `json:"content"`
}

type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
	BuiltAt   string `json:"built_at"`
}
