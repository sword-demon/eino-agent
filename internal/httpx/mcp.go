package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/dto"
	"eino-agent/internal/mcp"
)

// mcpStatuser is what the MCP status endpoint needs. A narrow interface keeps
// httpx decoupled from the concrete mcp.Manager and makes the "not
// configured" branch (nil Deps.MCP) explicit.
type mcpStatuser interface {
	Status() []mcp.ServerState
}

// mcpServers handles GET /api/mcp/servers.
func (h *handler) mcpServers(c *gin.Context) {
	states := h.mcp.Status()
	result := make([]dto.MCPServerStatus, 0, len(states))
	for _, state := range states {
		tools := state.Tools
		if tools == nil {
			tools = []string{}
		}
		result = append(result, dto.MCPServerStatus{
			Name:      state.Name,
			Transport: state.Transport,
			Connected: state.Connected,
			Tools:     tools,
		})
	}
	c.JSON(http.StatusOK, dto.OK(dto.MCPServersResult{Servers: result}, traceID(c)))
}
