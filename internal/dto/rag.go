package dto

// RAGIndexRequest is the POST /api/rag/index body. Path is optional and
// relative to the workspace root; empty means the whole workspace.
type RAGIndexRequest struct {
	Path string `json:"path"`
}

// RAGIndexResult reports one rebuild pass.
type RAGIndexResult struct {
	Files      int   `json:"files"`
	Chunks     int   `json:"chunks"`
	Skipped    int   `json:"skipped"`
	DurationMS int64 `json:"duration_ms"`
}

// RAGStatusResult is the GET /api/rag/status payload.
type RAGStatusResult struct {
	IndexedFiles  int    `json:"indexed_files"`
	Chunks        int    `json:"chunks"`
	HasEmbedding  bool   `json:"has_embedding"`
	Model         string `json:"model"`
	Dimensions    int    `json:"dimensions"`
	LastIndexedAt string `json:"last_indexed_at"`
}
