package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"eino-agent/internal/store"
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
	AppendMessage(ctx context.Context, sessionID string, role store.Role, content string) (*store.Message, error)
	AppendMessageWithID(ctx context.Context, id, sessionID string, role store.Role, content, renderEvents string) (*store.Message, error)
}

// Chatter is the agent capability the conversation service needs.
type Chatter interface {
	Chat(ctx context.Context, input string) (string, error)
	Stream(ctx context.Context, input string, onDelta func(string) error) error
}

type Service struct {
	store   Store
	chatter Chatter
	logger  *slog.Logger
}

func New(st Store, chatter Chatter, logger *slog.Logger) (*Service, error) {
	if st == nil {
		return nil, errors.New("store is required")
	}
	if chatter == nil {
		return nil, errors.New("chatter is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{store: st, chatter: chatter, logger: logger}, nil
}

type ChatInput struct {
	UserID    string
	SessionID string
	Content   string
}

type ChatOutput struct {
	SessionID string
	MessageID string
	Content   string
}

// StreamEventType identifies one event in a streamed chat turn.
type StreamEventType string

const (
	EventReady   StreamEventType = "ready"
	EventSession StreamEventType = "session"
	EventDelta   StreamEventType = "delta"
	EventDone    StreamEventType = "done"
	EventError   StreamEventType = "error"
)

// StreamEvent is the transport-neutral view of one SSE event. The HTTP layer
// maps Type and Err onto the wire contract.
type StreamEvent struct {
	Type      StreamEventType
	Status    string
	SessionID string
	Title     string
	Content   string
	MessageID string
	Err       error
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

	if _, err := s.store.AppendMessage(ctx, session.ID, store.RoleUser, content); err != nil {
		return nil, fmt.Errorf("save user message: %w", err)
	}

	reply, err := s.chatter.Chat(ctx, content)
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

	if err := emit(StreamEvent{
		Type:      EventSession,
		SessionID: session.ID,
		Title:     session.Title,
	}); err != nil {
		return fmt.Errorf("emit session event: %w", err)
	}

	if _, err := s.store.AppendMessage(ctx, session.ID, store.RoleUser, content); err != nil {
		wrapped := fmt.Errorf("save user message: %w", err)
		s.logger.Error("stream chat failed", "error", wrapped, "session_id", session.ID)
		return s.streamFailure(emit, wrapped)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var reply strings.Builder
	err = s.chatter.Stream(runCtx, content, func(delta string) error {
		if delta == "" {
			return nil
		}
		reply.WriteString(delta)
		return emit(StreamEvent{Type: EventDelta, Content: delta})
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
	renderEvents, err := renderEventsFor(input.SessionID, session, messageID)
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

func (s *Service) streamFailure(emit StreamSink, err error) error {
	if emitErr := emit(StreamEvent{Type: EventError, Err: err}); emitErr != nil {
		return fmt.Errorf("emit error event: %w", emitErr)
	}
	return err
}

type replayEvent struct {
	Type      string `json:"type"`
	Status    string `json:"status,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title,omitempty"`
	MessageID string `json:"message_id,omitempty"`
}

func renderEventsFor(requestedSessionID string, session *store.Session, messageID string) (string, error) {
	events := []replayEvent{
		{Type: string(EventReady), Status: "connected", SessionID: strings.TrimSpace(requestedSessionID)},
		{Type: string(EventSession), SessionID: session.ID, Title: session.Title},
		{Type: string(EventDone), SessionID: session.ID, MessageID: messageID},
	}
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
