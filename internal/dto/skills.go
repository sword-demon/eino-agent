package dto

// SkillInfo is one skill's entry in GET /api/skills.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SkillsResult is the payload of GET /api/skills.
type SkillsResult struct {
	Skills []SkillInfo `json:"skills"`
}
