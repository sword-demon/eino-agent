package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"eino-agent/internal/store"
	worktool "eino-agent/internal/tool"
)

// DemoUserID is the fixed P1 identity until authentication is introduced.
const DemoUserID = "demo-user"

const maxContentRunes = 32768

var (
	ErrEmptyContent     = errors.New("content is required")
	ErrContentTooLong   = errors.New("content is too long")
	ErrSessionNotFound  = errors.New("session not found")
	ErrSessionForbidden = errors.New("session does not belong to user")
)

// Store is the persistence capability the conversation service needs.
type Store interface {
	CreateSession(ctx context.Context, userID string) (*store.Session, error)
	GetSession(ctx context.Context, id string) (*store.Session, error)
	ListSessionsPage(ctx context.Context, userID string, limit, offset int) ([]store.Session, bool, error)
	DeleteSession(ctx context.Context, userID, id string) error
	UpdateSessionTitle(ctx context.Context, id, title string) error
	AppendMessage(ctx context.Context, sessionID string, role store.Role, content string) (*store.Message, error)
	AppendMessageWithID(ctx context.Context, id, sessionID string, role store.Role, content, renderEvents string) (*store.Message, error)
	ListMessagesPage(ctx context.Context, sessionID string, limit, offset int) ([]store.Message, bool, error)
	ListRecentMessages(ctx context.Context, sessionID string, limit int) ([]store.Message, error)
	UpsertProfile(ctx context.Context, userID string, input store.ProfileInput) (*store.Profile, error)
	GetProfile(ctx context.Context, userID string) (*store.Profile, error)
}

// Chatter is the agent capability the conversation service needs.
type Chatter interface {
	Chat(ctx context.Context, input string) (string, error)
	Stream(ctx context.Context, input string, onEvent func(worktool.Event) error) error
	ChatWithHistory(ctx context.Context, history []*schema.Message, input string) (string, error)
	StreamWithHistory(ctx context.Context, history []*schema.Message, input string, onEvent func(worktool.Event) error) error
}

type Service struct {
	store        Store
	chatter      Chatter
	logger       *slog.Logger
	historyLimit int
}

const defaultHistoryLimit = 20

func New(st Store, chatter Chatter, logger *slog.Logger, historyLimit ...int) (*Service, error) {
	if st == nil {
		return nil, errors.New("store is required")
	}
	if chatter == nil {
		return nil, errors.New("chatter is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	limit := defaultHistoryLimit
	if len(historyLimit) > 0 && historyLimit[0] > 0 {
		limit = historyLimit[0]
	}
	return &Service{store: st, chatter: chatter, logger: logger, historyLimit: limit}, nil
}

type ChatInput struct {
	UserID      string
	SessionID   string
	Content     string
	Profile     *store.ProfileInput
	ProjectPath string
}

type ChatOutput struct {
	SessionID string
	MessageID string
	Content   string
}

// StreamEventType identifies one event in a streamed chat turn.
type StreamEventType string

const (
	EventReady      StreamEventType = "ready"
	EventSession    StreamEventType = "session"
	EventObserve    StreamEventType = "observe"
	EventToolCall   StreamEventType = "tool_call"
	EventToolResult StreamEventType = "tool_result"
	EventDelta      StreamEventType = "delta"
	EventDone       StreamEventType = "done"
	EventError      StreamEventType = "error"
)

// StreamEvent is the transport-neutral view of one SSE event. The HTTP layer
// maps Type and Err onto the wire contract.
type StreamEvent struct {
	Type       StreamEventType
	AgentName  string
	Status     string
	SessionID  string
	Title      string
	Content    string
	MessageID  string
	CallID     string
	Name       string
	Arguments  string
	Result     string
	Error      string
	DurationMS int64
	Truncated  bool
	Code       int
	Err        error
}

// StreamSink writes one event to the client. Returning an error aborts the run.
type StreamSink func(StreamEvent) error

// Chat persists the user turn, asks the agent, then persists the assistant
// turn. A model failure keeps the user message and creates no assistant message.
func (s *Service) Chat(ctx context.Context, input ChatInput) (*ChatOutput, error) {
	content := input.Content
	if strings.TrimSpace(content) == "" {
		return nil, ErrEmptyContent
	}
	if len([]rune(content)) > maxContentRunes {
		return nil, ErrContentTooLong
	}

	userID := strings.TrimSpace(input.UserID)
	if userID == "" {
		userID = DemoUserID
	}

	session, err := s.resolveSession(ctx, userID, strings.TrimSpace(input.SessionID))
	if err != nil {
		return nil, err
	}

	profile, err := s.profileFor(ctx, userID, input.Profile)
	if err != nil {
		return nil, err
	}
	history, err := s.store.ListRecentMessages(ctx, session.ID, s.historyLimit)
	if err != nil {
		return nil, fmt.Errorf("load history: %w", err)
	}

	if _, err := s.store.AppendMessage(ctx, session.ID, store.RoleUser, content); err != nil {
		return nil, fmt.Errorf("save user message: %w", err)
	}
	if session.HasDefaultTitle() {
		title := titleFromContent(content)
		if err := s.store.UpdateSessionTitle(ctx, session.ID, title); err != nil {
			return nil, fmt.Errorf("update session title: %w", err)
		}
		session.Title = title
	}

	reply, err := s.chatter.ChatWithHistory(ctx, historyMessages(history, profile, input.ProjectPath), content)
	if err != nil {
		return nil, fmt.Errorf("chat: %w", err)
	}

	assistant, err := s.store.AppendMessage(ctx, session.ID, store.RoleAssistant, reply)
	if err != nil {
		return nil, fmt.Errorf("save assistant message: %w", err)
	}

	s.logger.Info("chat completed",
		"session_id", session.ID,
		"assistant_message_id", assistant.ID,
		"reply_runes", len([]rune(reply)),
	)
	return &ChatOutput{SessionID: session.ID, MessageID: assistant.ID, Content: reply}, nil
}

// ChatStream persists the user turn, forwards model deltas, then persists the
// assistant turn and a replayable event timeline. A failed or cancelled run
// keeps the user message and creates no assistant message.
func (s *Service) ChatStream(ctx context.Context, input ChatInput, emit StreamSink) error {
	if emit == nil {
		return errors.New("stream sink is required")
	}
	if err := emit(StreamEvent{
		Type:      EventReady,
		Status:    "connected",
		SessionID: strings.TrimSpace(input.SessionID),
	}); err != nil {
		return fmt.Errorf("emit ready event: %w", err)
	}

	content := input.Content
	if strings.TrimSpace(content) == "" {
		return s.streamFailure(emit, ErrEmptyContent)
	}
	if len([]rune(content)) > maxContentRunes {
		return s.streamFailure(emit, ErrContentTooLong)
	}

	userID := strings.TrimSpace(input.UserID)
	if userID == "" {
		userID = DemoUserID
	}
	session, err := s.resolveSession(ctx, userID, strings.TrimSpace(input.SessionID))
	if err != nil {
		return s.streamFailure(emit, err)
	}

	profile, err := s.profileFor(ctx, userID, input.Profile)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	history, err := s.store.ListRecentMessages(ctx, session.ID, s.historyLimit)
	if err != nil {
		wrapped := fmt.Errorf("load history: %w", err)
		s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}

	if _, err := s.store.AppendMessage(ctx, session.ID, store.RoleUser, content); err != nil {
		wrapped := fmt.Errorf("save user message: %w", err)
		s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}
	if session.HasDefaultTitle() {
		title := titleFromContent(content)
		if err := s.store.UpdateSessionTitle(ctx, session.ID, title); err != nil {
			wrapped := fmt.Errorf("update session title: %w", err)
			s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
			return s.streamFailure(emit, wrapped)
		}
		session.Title = title
	}

	if err := emit(StreamEvent{
		Type:      EventSession,
		SessionID: session.ID,
		Title:     session.Title,
	}); err != nil {
		return fmt.Errorf("emit session event: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var reply strings.Builder
	var toolEvents []StreamEvent
	var eventMu sync.Mutex
	err = s.chatter.StreamWithHistory(runCtx, historyMessages(history, profile, input.ProjectPath), content, func(event worktool.Event) error {
		// The main event loop and tool goroutines can emit concurrently.
		eventMu.Lock()
		defer eventMu.Unlock()
		switch event.Kind {
		case worktool.EventDelta:
			if event.Content == "" {
				return nil
			}
			reply.WriteString(event.Content)
			return emit(StreamEvent{Type: EventDelta, Content: event.Content})
		case worktool.EventObserve:
			mapped := StreamEvent{
				Type:      EventObserve,
				AgentName: event.AgentName,
				Content:   event.Content,
			}
			toolEvents = append(toolEvents, mapped)
			return emit(mapped)
		case worktool.EventToolCall:
			mapped := StreamEvent{
				Type:      EventToolCall,
				CallID:    event.CallID,
				Name:      event.Name,
				Arguments: event.Arguments,
			}
			toolEvents = append(toolEvents, mapped)
			return emit(mapped)
		case worktool.EventToolResult:
			mapped := StreamEvent{
				Type:       EventToolResult,
				CallID:     event.CallID,
				Name:       event.Name,
				Result:     event.Result,
				Error:      event.Error,
				DurationMS: event.DurationMS,
				Truncated:  event.Truncated,
				Code:       event.Code,
			}
			toolEvents = append(toolEvents, mapped)
			return emit(mapped)
		default:
			return nil
		}
	})
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			// The client went away; there is no one to receive an error event.
			return err
		}
		s.logger.Error("stream chat failed", "error", err, "session_id", session.ID)
		return s.streamFailure(emit, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(reply.String()) == "" {
		return s.streamFailure(emit, errors.New("agent returned an empty response"))
	}

	messageID := uuid.NewString()
	renderEvents, err := renderEventsFor(input.SessionID, session, messageID, toolEvents)
	if err != nil {
		return s.streamFailure(emit, err)
	}
	assistant, err := s.store.AppendMessageWithID(ctx, messageID, session.ID, store.RoleAssistant, reply.String(), renderEvents)
	if err != nil {
		wrapped := fmt.Errorf("save assistant message: %w", err)
		s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}

	if err := emit(StreamEvent{
		Type:      EventDone,
		SessionID: session.ID,
		MessageID: assistant.ID,
	}); err != nil {
		return fmt.Errorf("emit done event: %w", err)
	}
	s.logger.Info("stream chat completed",
		"session_id", session.ID,
		"assistant_message_id", assistant.ID,
		"reply_runes", len([]rune(reply.String())),
	)
	return nil
}

// SessionPage is one page of a user's sessions.
type SessionPage struct {
	Items      []store.Session
	HasMore    bool
	NextOffset int
}

// MessagePage is one page of a session's messages.
type MessagePage struct {
	Items      []store.Message
	HasMore    bool
	NextOffset int
}

func (s *Service) ListSessions(ctx context.Context, userID string, limit, offset int) (SessionPage, error) {
	userID = defaultUserID(userID)
	items, hasMore, err := s.store.ListSessionsPage(ctx, userID, limit, offset)
	if err != nil {
		return SessionPage{}, err
	}
	return SessionPage{Items: items, HasMore: hasMore, NextOffset: offset + len(items)}, nil
}

func (s *Service) GetSession(ctx context.Context, userID, id string) (*store.Session, error) {
	return s.ownedSession(ctx, defaultUserID(userID), id)
}

func (s *Service) ListMessages(ctx context.Context, userID, id string, limit, offset int) (MessagePage, error) {
	if _, err := s.ownedSession(ctx, defaultUserID(userID), id); err != nil {
		return MessagePage{}, err
	}
	items, hasMore, err := s.store.ListMessagesPage(ctx, id, limit, offset)
	if err != nil {
		return MessagePage{}, err
	}
	return MessagePage{Items: items, HasMore: hasMore, NextOffset: offset + len(items)}, nil
}

func (s *Service) DeleteSession(ctx context.Context, userID, id string) error {
	userID = defaultUserID(userID)
	if _, err := s.ownedSession(ctx, userID, id); err != nil {
		return err
	}
	if err := s.store.DeleteSession(ctx, userID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	return nil
}

func (s *Service) ownedSession(ctx context.Context, userID, id string) (*store.Session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrSessionNotFound
	}
	session, err := s.store.GetSession(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	if session.UserID != userID {
		return nil, ErrSessionForbidden
	}
	return session, nil
}

func (s *Service) profileFor(ctx context.Context, userID string, input *store.ProfileInput) (*store.Profile, error) {
	if input != nil {
		if _, err := s.store.UpsertProfile(ctx, userID, *input); err != nil {
			return nil, fmt.Errorf("save profile: %w", err)
		}
	}
	profile, err := s.store.GetProfile(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load profile: %w", err)
	}
	return profile, nil
}

func historyMessages(messages []store.Message, profile *store.Profile, projectPath string) []*schema.Message {
	history := make([]*schema.Message, 0, len(messages)+1)
	var system []string
	if prompt := profilePrompt(profile); prompt != "" {
		system = append(system, prompt)
	}
	if prompt := projectPathPrompt(projectPath); prompt != "" {
		system = append(system, prompt)
	}
	if len(system) > 0 {
		history = append(history, schema.SystemMessage(strings.Join(system, "\n\n")))
	}
	for _, message := range messages {
		switch message.Role {
		case store.RoleUser:
			history = append(history, schema.UserMessage(message.Content))
		case store.RoleAssistant:
			history = append(history, schema.AssistantMessage(message.Content, nil))
		}
	}
	return history
}

func projectPathPrompt(projectPath string) string {
	if projectPath = strings.TrimSpace(projectPath); projectPath == "" {
		return ""
	}
	return "当前项目路径：" + projectPath
}

func profilePrompt(profile *store.Profile) string {
	if profile == nil {
		return ""
	}
	var lines []string
	add := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			lines = append(lines, "- "+label+"："+value)
		}
	}
	add("用户类型", profile.UserType)
	add("技能水平", profile.SkillLevel)
	add("目标类型", profile.GoalType)
	if len(profile.PurchasedCourses) > 0 {
		add("已购课程", strings.Join(profile.PurchasedCourses, "、"))
	}
	add("当前主题", profile.CurrentTopic)
	add("当前阶段", profile.CurrentStage)
	if len(lines) == 0 {
		return ""
	}
	return "用户画像：\n" + strings.Join(lines, "\n")
}

func titleFromContent(content string) string {
	title := strings.Join(strings.Fields(content), " ")
	runes := []rune(title)
	if len(runes) > 40 {
		title = string(runes[:40])
	}
	return title
}

func defaultUserID(userID string) string {
	if userID = strings.TrimSpace(userID); userID == "" {
		return DemoUserID
	}
	return userID
}

func (s *Service) streamFailure(emit StreamSink, err error) error {
	if emitErr := emit(StreamEvent{Type: EventError, Err: err}); emitErr != nil {
		return fmt.Errorf("emit error event: %w", emitErr)
	}
	return err
}

type replayEvent struct {
	Type       string `json:"type"`
	AgentName  string `json:"agent_name,omitempty"`
	Message    string `json:"message,omitempty"`
	Status     string `json:"status,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Title      string `json:"title,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	CallID     string `json:"call_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Code       int    `json:"code,omitempty"`
}

func renderEventsFor(requestedSessionID string, session *store.Session, messageID string, toolEvents []StreamEvent) (string, error) {
	events := []replayEvent{
		{Type: string(EventReady), Status: "connected", SessionID: strings.TrimSpace(requestedSessionID)},
		{Type: string(EventSession), SessionID: session.ID, Title: session.Title},
	}
	for _, event := range toolEvents {
		var duration *int64
		if event.Type == EventToolResult {
			ms := event.DurationMS
			duration = &ms
		}
		var message string
		if event.Type == EventObserve {
			message = event.Content
		}
		events = append(events, replayEvent{
			Type:       string(event.Type),
			AgentName:  event.AgentName,
			Message:    message,
			CallID:     event.CallID,
			Name:       event.Name,
			Arguments:  event.Arguments,
			Result:     event.Result,
			Error:      event.Error,
			DurationMS: duration,
			Truncated:  event.Truncated,
			Code:       event.Code,
		})
	}
	events = append(events, replayEvent{Type: string(EventDone), SessionID: session.ID, MessageID: messageID})
	data, err := json.Marshal(events)
	if err != nil {
		return "", fmt.Errorf("encode render events: %w", err)
	}
	return string(data), nil
}

func (s *Service) resolveSession(ctx context.Context, userID, sessionID string) (*store.Session, error) {
	if sessionID == "" {
		session, err := s.store.CreateSession(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("create session: %w", err)
		}
		return session, nil
	}

	session, err := s.store.GetSession(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get session: %w", err)
	}
	if session.UserID != userID {
		return nil, ErrSessionForbidden
	}
	return session, nil
}
