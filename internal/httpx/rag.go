package httpx

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/dto"
	"eino-agent/internal/rag"
)

// ragIndexer is what the RAG endpoints need from the indexing pipeline.
// A narrow interface keeps httpx decoupled from the concrete Indexer and
// makes the "not configured" branch (nil Deps.RAG) explicit.
type ragIndexer interface {
	Rebuild(ctx context.Context, subPath string) (rag.RebuildResult, error)
	Status() rag.IndexStatus
}

// ragIndex handles POST /api/rag/index: re-index the workspace (or a
// sub-path). A path outside the workspace is a 400 envelope.
func (h *handler) ragIndex(c *gin.Context) {
	var request dto.RAGIndexRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, "request body must be valid JSON", traceID(c)))
		return
	}
	result, err := h.rag.Rebuild(c.Request.Context(), request.Path)
	if err != nil {
		if isRAGPathError(err) {
			c.JSON(http.StatusOK, dto.Error(dto.CodeBadRequest, err.Error(), traceID(c)))
			return
		}
		h.logger.Error("rag index failed", "error", err, "request_id", traceID(c))
		c.JSON(http.StatusOK, dto.Error(dto.CodeInternal, "rag index failed", traceID(c)))
		return
	}
	c.JSON(http.StatusOK, dto.OK(dto.RAGIndexResult{
		Files:      result.Files,
		Chunks:     result.Chunks,
		Skipped:    result.Skipped,
		DurationMS: result.DurationMS,
	}, traceID(c)))
}

// ragStatus handles GET /api/rag/status.
func (h *handler) ragStatus(c *gin.Context) {
	status := h.rag.Status()
	c.JSON(http.StatusOK, dto.OK(dto.RAGStatusResult{
		IndexedFiles:  status.IndexedFiles,
		Chunks:        status.Chunks,
		HasEmbedding:  status.HasEmbedding,
		Model:         status.Model,
		Dimensions:    status.Dimensions,
		LastIndexedAt: status.LastIndexedAt,
	}, traceID(c)))
}

// isRAGPathError reports whether the rebuild error is about a caller-supplied
// path (client fault, 400) rather than an indexing failure (server fault).
func isRAGPathError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "must stay inside the workspace") ||
		strings.Contains(msg, "must be relative to the workspace root")
}
