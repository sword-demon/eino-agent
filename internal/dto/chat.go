package dto

type ChatRequest struct {
	SessionID string `json:"session_id"`
	Content   string `json:"content"`
}

type ChatResponse struct {
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id"`
	Content   string `json:"content"`
}

type VersionResponse struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
	BuiltAt   string `json:"built_at"`
}
