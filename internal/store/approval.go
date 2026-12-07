package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ApprovalStatus is the lifecycle state of one destructive-command approval.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExecuted ApprovalStatus = "executed"
	ApprovalFailed   ApprovalStatus = "failed"
)

// Approval records a destructive command awaiting or past a user decision.
type Approval struct {
	ID           string         `gorm:"primaryKey;type:text"`
	SessionID    string         `gorm:"index:idx_approvals_session_status,priority:1;not null"`
	CheckpointID string         `gorm:"index;not null"`
	InterruptID  string         `gorm:"index;not null;default:''"`
	ToolName     string         `gorm:"not null"`
	Arguments    string         `gorm:"type:text;not null;default:''"`
	Status       ApprovalStatus `gorm:"index:idx_approvals_session_status,priority:2;not null"`
	Comment      string         `gorm:"type:text;not null;default:''"`
	Result       string         `gorm:"type:text;not null;default:''"`
	CreatedAt    time.Time      `gorm:"not null"`
	UpdatedAt    time.Time      `gorm:"not null"`
}

// Checkpoint is the persisted Eino agent state used by resume.
type Checkpoint struct {
	ID        string    `gorm:"primaryKey;type:text"`
	Data      []byte    `gorm:"not null"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`
}

// CreateApproval inserts a pending approval.
func (s *Store) CreateApproval(ctx context.Context, approval *Approval) error {
	if approval == nil {
		return errors.New("approval is required")
	}
	approval.ID = strings.TrimSpace(approval.ID)
	if approval.ID == "" {
		approval.ID = uuid.NewString()
	}
	approval.SessionID = strings.TrimSpace(approval.SessionID)
	approval.CheckpointID = strings.TrimSpace(approval.CheckpointID)
	approval.ToolName = strings.TrimSpace(approval.ToolName)
	if approval.SessionID == "" || approval.CheckpointID == "" || approval.ToolName == "" {
		return errors.New("approval session, checkpoint and tool are required")
	}
	if approval.Status == "" {
		approval.Status = ApprovalPending
	}
	if approval.Status != ApprovalPending {
		return fmt.Errorf("new approval must be pending, got %q", approval.Status)
	}
	now := time.Now().UTC()
	if approval.CreatedAt.IsZero() {
		approval.CreatedAt = now
	}
	approval.UpdatedAt = now
	if err := s.db.WithContext(ctx).Create(approval).Error; err != nil {
		return fmt.Errorf("create approval: %w", err)
	}
	return nil
}

// GetApproval returns one approval by ID.
func (s *Store) GetApproval(ctx context.Context, id string) (*Approval, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("approval id is required")
	}
	var approval Approval
	err := s.db.WithContext(ctx).First(&approval, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get approval: %w", err)
	}
	return &approval, nil
}

// GetPendingApproval returns the session's pending approval, if any.
func (s *Store) GetPendingApproval(ctx context.Context, sessionID string) (*Approval, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("session id is required")
	}
	var approval Approval
	err := s.db.WithContext(ctx).
		Where("session_id = ? AND status = ?", sessionID, ApprovalPending).
		Order("created_at ASC").
		First(&approval).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get pending approval: %w", err)
	}
	return &approval, nil
}

// ResolveApproval moves a pending approval to approved or rejected. It reports
// false when another request already resolved it.
func (s *Store) ResolveApproval(ctx context.Context, id string, status ApprovalStatus, comment, result string) (bool, error) {
	if status != ApprovalApproved && status != ApprovalRejected {
		return false, fmt.Errorf("invalid approval resolution %q", status)
	}
	resultDB := s.db.WithContext(ctx).
		Model(&Approval{}).
		Where("id = ? AND status = ?", strings.TrimSpace(id), ApprovalPending).
		Updates(map[string]any{
			"status":     status,
			"comment":    comment,
			"result":     result,
			"updated_at": time.Now().UTC(),
		})
	if resultDB.Error != nil {
		return false, fmt.Errorf("resolve approval: %w", resultDB.Error)
	}
	return resultDB.RowsAffected > 0, nil
}

// FinishApproval records the outcome of an approved command.
func (s *Store) FinishApproval(ctx context.Context, id string, status ApprovalStatus, result string) (bool, error) {
	if status != ApprovalExecuted && status != ApprovalFailed {
		return false, fmt.Errorf("invalid approval finish status %q", status)
	}
	resultDB := s.db.WithContext(ctx).
		Model(&Approval{}).
		Where("id = ? AND status = ?", strings.TrimSpace(id), ApprovalApproved).
		Updates(map[string]any{
			"status":     status,
			"result":     result,
			"updated_at": time.Now().UTC(),
		})
	if resultDB.Error != nil {
		return false, fmt.Errorf("finish approval: %w", resultDB.Error)
	}
	return resultDB.RowsAffected > 0, nil
}

// SetApprovalInterrupt records the root interrupt ID for audit and resume.
func (s *Store) SetApprovalInterrupt(ctx context.Context, id, interruptID string) error {
	result := s.db.WithContext(ctx).
		Model(&Approval{}).
		Where("id = ?", strings.TrimSpace(id)).
		Updates(map[string]any{
			"interrupt_id": strings.TrimSpace(interruptID),
			"updated_at":   time.Now().UTC(),
		})
	if result.Error != nil {
		return fmt.Errorf("set approval interrupt: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// SaveCheckpoint upserts one serialized agent checkpoint.
func (s *Store) SaveCheckpoint(ctx context.Context, id string, data []byte) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("checkpoint id is required")
	}
	now := time.Now().UTC()
	checkpoint := &Checkpoint{ID: id, Data: data, CreatedAt: now, UpdatedAt: now}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"data":       data,
			"updated_at": now,
		}),
	}).Create(checkpoint).Error; err != nil {
		return fmt.Errorf("save checkpoint: %w", err)
	}
	return nil
}

// LoadCheckpoint returns a checkpoint and whether it exists.
func (s *Store) LoadCheckpoint(ctx context.Context, id string) ([]byte, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false, errors.New("checkpoint id is required")
	}
	var checkpoint Checkpoint
	err := s.db.WithContext(ctx).First(&checkpoint, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load checkpoint: %w", err)
	}
	return checkpoint.Data, true, nil
}

// DeleteCheckpoint removes a checkpoint; deleting an absent checkpoint is not
// an error so resume completion stays idempotent.
func (s *Store) DeleteCheckpoint(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("checkpoint id is required")
	}
	if err := s.db.WithContext(ctx).Delete(&Checkpoint{}, "id = ?", id).Error; err != nil {
		return fmt.Errorf("delete checkpoint: %w", err)
	}
	return nil
}

// CheckpointStore adapts Store to Eino's checkpoint store interface.
type CheckpointStore struct {
	store *Store
}

// Checkpoints returns the Eino adapter for this store.
func (s *Store) Checkpoints() *CheckpointStore {
	return &CheckpointStore{store: s}
}

func (c *CheckpointStore) Get(ctx context.Context, checkPointID string) ([]byte, bool, error) {
	return c.store.LoadCheckpoint(ctx, checkPointID)
}

func (c *CheckpointStore) Set(ctx context.Context, checkPointID string, checkPoint []byte) error {
	return c.store.SaveCheckpoint(ctx, checkPointID, checkPoint)
}
