package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/dto"
	"eino-agent/internal/skill"
)

// skillLister is what the skills status endpoint needs. A narrow interface
// keeps httpx decoupled from the concrete skill loader (same pattern as
// mcpStatuser, which re-declares nothing and uses mcp.ServerState directly);
// nil Deps.Skills means the feature is off and the endpoint is not registered.
type skillLister interface {
	List() []skill.Skill
}

// skills handles GET /api/skills.
func (h *handler) skills(c *gin.Context) {
	entries := h.skillsSource.List()
	result := make([]dto.SkillInfo, 0, len(entries))
	for _, s := range entries {
		result = append(result, dto.SkillInfo{Name: s.Name, Description: s.Description})
	}
	c.JSON(http.StatusOK, dto.OK(dto.SkillsResult{Skills: result}, traceID(c)))
}
