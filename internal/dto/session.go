package dto

import (
	"encoding/json"
	"time"
)

// ProfileRequest is the optional learning profile sent with a chat turn.
type ProfileRequest struct {
	UserType         string   `json:"user_type"`
	SkillLevel       string   `json:"skill_level"`
	GoalType         string   `json:"goal_type"`
	PurchasedCourses []string `json:"purchased_courses"`
	CurrentTopic     string   `json:"current_topic"`
	CurrentStage     string   `json:"current_stage"`
}

// SessionItem is the list/detail view of a session.
type SessionItem struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	ProjectPath string    `json:"project_path"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type SessionListData struct {
	Items      []SessionItem `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextOffset int           `json:"next_offset"`
}

// MessageItem is one persisted chat message, including its replay timeline.
// Assistant messages carry the usage and cost of the turn that produced them;
// user messages leave both empty.
type MessageItem struct {
	ID           string          `json:"id"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	RenderEvents json.RawMessage `json:"render_events"`
	CreatedAt    time.Time       `json:"created_at"`
	Usage        *Usage          `json:"usage,omitempty"`
	Cost         *Cost           `json:"cost,omitempty"`
}

type MessageListData struct {
	Items      []MessageItem `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextOffset int           `json:"next_offset"`
}
