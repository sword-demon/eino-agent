package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("record not found")

const defaultSessionTitle = "新会话"

// Role identifies who authored a chat message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Valid reports whether the role is one the P1 store accepts.
func (r Role) Valid() bool {
	return r == RoleUser || r == RoleAssistant
}

// Store owns the SQLite connection and the P1 persistence operations.
type Store struct {
	db *gorm.DB
}

type Session struct {
	ID        string    `gorm:"primaryKey;type:text"`
	UserID    string    `gorm:"index;not null"`
	Title     string    `gorm:"not null"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`
}

type Message struct {
	ID           string    `gorm:"primaryKey;type:text"`
	SessionID    string    `gorm:"index;not null"`
	Role         Role      `gorm:"not null"`
	Content      string    `gorm:"not null"`
	RenderEvents string    `gorm:"type:text;not null;default:''"`
	CreatedAt    time.Time `gorm:"not null"`
}

func (Message) TableName() string {
	return "chat_messages"
}

// Open creates the SQLite file and applies the P1 schema.
func Open(path string, busyTimeout time.Duration) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("sqlite path is required")
	}
	if busyTimeout <= 0 {
		return nil, errors.New("sqlite busy timeout must be positive")
	}
	busyMillis := busyTimeout.Milliseconds()
	if busyMillis < 1 {
		busyMillis = 1
	}
	if path != ":memory:" {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("sqlite path %q: create directory: %w", path, err)
			}
		}
	}

	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	if err != nil {
		return nil, fmt.Errorf("sqlite path %q: open: %w", path, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("sqlite path %q: get connection: %w", path, err)
	}
	// The pure-Go SQLite driver is safest with one writer; serialising also
	// keeps PRAGMA settings effective for every statement.
	sqlDB.SetMaxOpenConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite path %q: ping: %w", path, err)
	}
	for _, pragma := range []string{
		fmt.Sprintf("PRAGMA busy_timeout = %d", busyMillis),
		"PRAGMA journal_mode = WAL",
		"PRAGMA foreign_keys = ON",
	} {
		if err := db.Exec(pragma).Error; err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("sqlite path %q: apply %q: %w", path, pragma, err)
		}
	}
	if err := db.AutoMigrate(&Session{}, &Message{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite path %q: migrate schema: %w", path, err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return fmt.Errorf("get sqlite connection: %w", err)
	}
	return sqlDB.Close()
}

func (s *Store) CreateSession(ctx context.Context, userID string) (*Session, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	now := time.Now().UTC()
	session := &Session{
		ID:        uuid.NewString(),
		UserID:    userID,
		Title:     defaultSessionTitle,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(session).Error; err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	return session, nil
}

func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	var session Session
	err := s.db.WithContext(ctx).First(&session, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get session: %w", err)
	}
	return &session, nil
}

func (s *Store) ListSessions(ctx context.Context, userID string) ([]Session, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	var sessions []Session
	if err := s.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC").
		Find(&sessions).Error; err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return sessions, nil
}

func (s *Store) AppendMessage(ctx context.Context, sessionID string, role Role, content string) (*Message, error) {
	return s.AppendMessageWithID(ctx, uuid.NewString(), sessionID, role, content, "")
}

// AppendMessageWithID persists a message with a caller-supplied ID. Streaming
// replies need the assistant ID before the message is written so the done
// event and the caller's rendered timeline agree.
func (s *Store) AppendMessageWithID(ctx context.Context, id, sessionID string, role Role, content, renderEvents string) (*Message, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("message id is required")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	if !role.Valid() {
		return nil, fmt.Errorf("unsupported message role %q", role)
	}
	if renderEvents != "" && !json.Valid([]byte(renderEvents)) {
		return nil, errors.New("render events must be valid JSON")
	}

	message := &Message{
		ID:           id,
		SessionID:    sessionID,
		Role:         role,
		Content:      content,
		RenderEvents: renderEvents,
		CreatedAt:    time.Now().UTC(),
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(message).Error; err != nil {
			return err
		}
		result := tx.Model(&Session{}).Where("id = ?", sessionID).Update("updated_at", message.CreatedAt)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("append %s message: %w", role, err)
	}
	return message, nil
}

func (s *Store) ListMessages(ctx context.Context, sessionID string) ([]Message, error) {
	var messages []Message
	if err := s.db.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("created_at ASC, id ASC").
		Find(&messages).Error; err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	return messages, nil
}
