package conversation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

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
}

// Chatter is the agent capability the conversation service needs.
type Chatter interface {
	Chat(ctx context.Context, input string) (string, error)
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
