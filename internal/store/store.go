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
	"gorm.io/gorm/clause"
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
	ID          string         `gorm:"primaryKey;type:text"`
	UserID      string         `gorm:"index:idx_sessions_user_updated,priority:1;not null"`
	Title       string         `gorm:"not null"`
	ProjectPath string         `gorm:"not null;default:''"`
	CreatedAt   time.Time      `gorm:"not null"`
	UpdatedAt   time.Time      `gorm:"index:idx_sessions_user_updated,priority:2;not null"`
	DeletedAt   gorm.DeletedAt `gorm:"index"`
}

// HasDefaultTitle reports whether the session still needs a title generated
// from its first user message.
func (s *Session) HasDefaultTitle() bool {
	return s.Title == defaultSessionTitle
}

type Profile struct {
	ID               uint      `gorm:"primaryKey"`
	UserID           string    `gorm:"uniqueIndex;not null"`
	UserType         string    `gorm:"not null;default:''"`
	SkillLevel       string    `gorm:"not null;default:''"`
	GoalType         string    `gorm:"not null;default:''"`
	PurchasedCourses []string  `gorm:"serializer:json"`
	CurrentTopic     string    `gorm:"not null;default:''"`
	CurrentStage     string    `gorm:"not null;default:''"`
	CreatedAt        time.Time `gorm:"not null"`
	UpdatedAt        time.Time `gorm:"not null"`
}

// ProfileInput is the caller-supplied profile shape used for upserts.
type ProfileInput struct {
	UserType         string
	SkillLevel       string
	GoalType         string
	PurchasedCourses []string
	CurrentTopic     string
	CurrentStage     string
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

// IdempotencyRecord stores the result of one completed or interrupted chat
// turn so a retry with the same key can replay it instead of running again.
type IdempotencyRecord struct {
	ID          uint      `gorm:"primaryKey"`
	UserID      string    `gorm:"uniqueIndex:idx_idempotency_user_key,priority:1;not null"`
	Key         string    `gorm:"column:idempotency_key;uniqueIndex:idx_idempotency_user_key,priority:2;not null"`
	RequestHash string    `gorm:"not null"`
	SessionID   string    `gorm:"not null"`
	Response    string    `gorm:"type:text;not null"`
	CreatedAt   time.Time `gorm:"not null"`
	UpdatedAt   time.Time `gorm:"not null"`
}

func (IdempotencyRecord) TableName() string {
	return "idempotency_records"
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
	if err := db.AutoMigrate(&Session{}, &Message{}, &Profile{}, &Approval{}, &Checkpoint{}, &IdempotencyRecord{}, &ModelCall{}, &Span{}, &RAGChunk{}, &RevokedToken{}, &UserRevocation{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite path %q: migrate schema: %w", path, err)
	}
	// Rows written before model_calls.user_id existed (P9) take their session
	// owner. Idempotent: only empty ids are touched, so this also repairs rows
	// whose session was missing at write time once the session exists.
	if err := db.Exec(`UPDATE model_calls SET user_id = COALESCE((SELECT user_id FROM sessions WHERE sessions.id = model_calls.session_id), '') WHERE user_id = ''`).Error; err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("sqlite path %q: backfill model call users: %w", path, err)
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

func (s *Store) CreateSession(ctx context.Context, userID, projectPath string) (*Session, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	now := time.Now().UTC()
	session := &Session{
		ID:          uuid.NewString(),
		UserID:      userID,
		Title:       defaultSessionTitle,
		ProjectPath: strings.TrimSpace(projectPath),
		CreatedAt:   now,
		UpdatedAt:   now,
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

func (s *Store) ListSessionsPage(ctx context.Context, userID string, limit, offset int) ([]Session, bool, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, false, errors.New("user id is required")
	}
	if limit <= 0 || offset < 0 {
		return nil, false, errors.New("invalid session page")
	}
	var sessions []Session
	if err := s.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("updated_at DESC, id DESC").
		Limit(limit + 1).
		Offset(offset).
		Find(&sessions).Error; err != nil {
		return nil, false, fmt.Errorf("list sessions: %w", err)
	}
	hasMore := len(sessions) > limit
	if hasMore {
		sessions = sessions[:limit]
	}
	return sessions, hasMore, nil
}

func (s *Store) DeleteSession(ctx context.Context, userID, id string) error {
	userID = strings.TrimSpace(userID)
	id = strings.TrimSpace(id)
	if userID == "" || id == "" {
		return errors.New("user id and session id are required")
	}
	result := s.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&Session{})
	if result.Error != nil {
		return fmt.Errorf("delete session: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateSessionTitle(ctx context.Context, id, title string) error {
	id = strings.TrimSpace(id)
	title = strings.TrimSpace(title)
	if id == "" || title == "" {
		return errors.New("session id and title are required")
	}
	// Updates pin updated_at to UTC explicitly: GORM's automatic timestamp uses
	// the local zone, which would mix offsets and break ordering by updated_at.
	now := time.Now().UTC()
	result := s.db.WithContext(ctx).
		Model(&Session{}).
		Where("id = ?", id).
		Updates(map[string]any{"title": title, "updated_at": now})
	if result.Error != nil {
		return fmt.Errorf("update session title: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSessionProjectPath persists the caller-validated project path a
// session should keep using when later requests omit project_path.
func (s *Store) UpdateSessionProjectPath(ctx context.Context, id, projectPath string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("session id is required")
	}
	now := time.Now().UTC()
	result := s.db.WithContext(ctx).
		Model(&Session{}).
		Where("id = ?", id).
		Updates(map[string]any{"project_path": strings.TrimSpace(projectPath), "updated_at": now})
	if result.Error != nil {
		return fmt.Errorf("update session project path: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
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

func (s *Store) ListMessagesPage(ctx context.Context, sessionID string, limit, offset int) ([]Message, bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, false, errors.New("session id is required")
	}
	if limit <= 0 || offset < 0 {
		return nil, false, errors.New("invalid message page")
	}
	var messages []Message
	if err := s.db.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("created_at ASC, id ASC").
		Limit(limit + 1).
		Offset(offset).
		Find(&messages).Error; err != nil {
		return nil, false, fmt.Errorf("list messages: %w", err)
	}
	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	}
	return messages, hasMore, nil
}

// ListRecentMessages returns the newest user/assistant messages in
// chronological order. Tool traffic is not stored as chat messages; the role
// filter keeps that invariant explicit.
func (s *Store) ListRecentMessages(ctx context.Context, sessionID string, limit int) ([]Message, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	if limit <= 0 {
		return nil, errors.New("history limit must be positive")
	}
	var messages []Message
	if err := s.db.WithContext(ctx).
		Where("session_id = ? AND role IN ?", sessionID, []Role{RoleUser, RoleAssistant}).
		Order("created_at DESC, id DESC").
		Limit(limit).
		Find(&messages).Error; err != nil {
		return nil, fmt.Errorf("list recent messages: %w", err)
	}
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	return messages, nil
}

func (s *Store) UpsertProfile(ctx context.Context, userID string, input ProfileInput) (*Profile, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	now := time.Now().UTC()
	profile := &Profile{
		UserID:           userID,
		UserType:         strings.TrimSpace(input.UserType),
		SkillLevel:       strings.TrimSpace(input.SkillLevel),
		GoalType:         strings.TrimSpace(input.GoalType),
		PurchasedCourses: input.PurchasedCourses,
		CurrentTopic:     strings.TrimSpace(input.CurrentTopic),
		CurrentStage:     strings.TrimSpace(input.CurrentStage),
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"user_type":         profile.UserType,
			"skill_level":       profile.SkillLevel,
			"goal_type":         profile.GoalType,
			"purchased_courses": profile.PurchasedCourses,
			"current_topic":     profile.CurrentTopic,
			"current_stage":     profile.CurrentStage,
			"updated_at":        profile.UpdatedAt,
		}),
	}).Create(profile).Error
	if err != nil {
		return nil, fmt.Errorf("upsert profile: %w", err)
	}
	return s.GetProfile(ctx, userID)
}

func (s *Store) GetProfile(ctx context.Context, userID string) (*Profile, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	var profile Profile
	err := s.db.WithContext(ctx).First(&profile, "user_id = ?", userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get profile: %w", err)
	}
	return &profile, nil
}

// GetIdempotencyRecord returns the stored result for a user's idempotency key.
func (s *Store) GetIdempotencyRecord(ctx context.Context, userID, key string) (*IdempotencyRecord, error) {
	userID = strings.TrimSpace(userID)
	key = strings.TrimSpace(key)
	if userID == "" || key == "" {
		return nil, errors.New("user id and idempotency key are required")
	}
	var record IdempotencyRecord
	err := s.db.WithContext(ctx).
		First(&record, "user_id = ? AND idempotency_key = ?", userID, key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get idempotency record: %w", err)
	}
	return &record, nil
}

// SaveIdempotencyRecord inserts or replaces a turn result. Callers only write
// records after the assistant message or approval is durable, so a retry never
// observes a half-finished turn.
func (s *Store) SaveIdempotencyRecord(ctx context.Context, record *IdempotencyRecord) error {
	if record == nil {
		return errors.New("idempotency record is required")
	}
	record.UserID = strings.TrimSpace(record.UserID)
	record.Key = strings.TrimSpace(record.Key)
	record.RequestHash = strings.TrimSpace(record.RequestHash)
	record.SessionID = strings.TrimSpace(record.SessionID)
	if record.UserID == "" || record.Key == "" || record.RequestHash == "" ||
		record.SessionID == "" || record.Response == "" {
		return errors.New("idempotency record user, key, hash, session and response are required")
	}
	now := time.Now().UTC()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	record.UpdatedAt = now
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "idempotency_key"}},
		DoUpdates: clause.Assignments(map[string]any{
			"request_hash": record.RequestHash,
			"session_id":   record.SessionID,
			"response":     record.Response,
			"updated_at":   record.UpdatedAt,
		}),
	}).Create(record).Error
	if err != nil {
		return fmt.Errorf("save idempotency record: %w", err)
	}
	return nil
}
