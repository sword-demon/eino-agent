package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RevokedToken denies one token until it expires. Only the SHA-256 of the
// token is stored (auth.HashToken), so the table never holds a usable
// credential; expires_at is the token's exp and only decides when the row may
// be pruned.
type RevokedToken struct {
	TokenHash string    `gorm:"primaryKey;type:text;size:64"`
	UserID    string    `gorm:"type:text;not null;default:'';index:idx_revoked_tokens_user"`
	ExpiresAt time.Time `gorm:"not null;index:idx_revoked_tokens_expires"`
	RevokedAt time.Time `gorm:"not null"`
}

// UserRevocation denies every token of a user issued before RevokedBefore.
// One row per user; the cutoff only ever moves forward.
type UserRevocation struct {
	UserID        string    `gorm:"primaryKey;type:text"`
	RevokedBefore time.Time `gorm:"not null"`
	RevokedAt     time.Time `gorm:"not null"`
}

// RevokeToken blacklists one token hash until expiresAt. Revoking the same
// token twice is idempotent: the row keeps the later expiry (a repeat must not
// shorten its life) and the first revoke time.
func (s *Store) RevokeToken(ctx context.Context, tokenHash, userID string, expiresAt, now time.Time) error {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash == "" {
		return errors.New("token hash is required")
	}
	if expiresAt.IsZero() {
		return errors.New("expires at is required")
	}
	if now.IsZero() {
		return errors.New("revoked at is required")
	}
	record := &RevokedToken{
		TokenHash: tokenHash,
		UserID:    strings.TrimSpace(userID),
		ExpiresAt: expiresAt.UTC(),
		RevokedAt: now.UTC(),
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "token_hash"}},
		DoUpdates: clause.Assignments(map[string]any{
			// A repeat revoke must not shorten the record or blank the owner,
			// so keep the later expiry and any user id already known.
			"user_id":    gorm.Expr("COALESCE(NULLIF(excluded.user_id, ''), revoked_tokens.user_id)"),
			"expires_at": gorm.Expr("MAX(revoked_tokens.expires_at, excluded.expires_at)"),
		}),
	}).Create(record).Error
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	return nil
}

// RevokeUserBefore denies every token of userID issued before revokedBefore.
// The cutoff is truncated to the second (D5) and only moves forward: a later
// call with an earlier timestamp cannot un-revoke anything.
func (s *Store) RevokeUserBefore(ctx context.Context, userID string, revokedBefore, now time.Time) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return errors.New("user id is required")
	}
	if revokedBefore.IsZero() {
		return errors.New("revoked before is required")
	}
	if now.IsZero() {
		return errors.New("revoked at is required")
	}
	record := &UserRevocation{
		UserID:        userID,
		RevokedBefore: revokedBefore.UTC().Truncate(time.Second),
		RevokedAt:     now.UTC(),
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"revoked_before": gorm.Expr("MAX(user_revocations.revoked_before, excluded.revoked_before)"),
			"revoked_at":     record.RevokedAt,
		}),
	}).Create(record).Error
	if err != nil {
		return fmt.Errorf("revoke user tokens: %w", err)
	}
	return nil
}

// Revoked reports whether the token is denied, either by its own hash or by its
// user's cutoff. A token without iat (zero issuedAt) is treated as revoked once
// the user has a cutoff: it cannot prove it was issued afterwards.
func (s *Store) Revoked(ctx context.Context, tokenHash, userID string, issuedAt time.Time) (bool, error) {
	tokenHash = strings.TrimSpace(tokenHash)
	if tokenHash != "" {
		var hits int64
		err := s.db.WithContext(ctx).Model(&RevokedToken{}).
			Where("token_hash = ?", tokenHash).
			Count(&hits).Error
		if err != nil {
			return false, fmt.Errorf("check revoked token: %w", err)
		}
		if hits > 0 {
			return true, nil
		}
	}

	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false, nil
	}
	var revocation UserRevocation
	err := s.db.WithContext(ctx).First(&revocation, "user_id = ?", userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check user revocation: %w", err)
	}
	if revocation.RevokedBefore.IsZero() {
		return false, nil
	}
	// Strictly before the cutoff: tokens minted in the same second survive, so
	// a freshly minted token is never caught by its own revocation.
	if issuedAt.IsZero() || issuedAt.Before(revocation.RevokedBefore) {
		return true, nil
	}
	return false, nil
}

// PruneRevocations deletes blacklist rows whose token has expired and reports
// how many went away. User cutoffs are one row per user and never pruned.
func (s *Store) PruneRevocations(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		return 0, errors.New("now is required")
	}
	result := s.db.WithContext(ctx).Where("expires_at < ?", now.UTC()).Delete(&RevokedToken{})
	if result.Error != nil {
		return 0, fmt.Errorf("prune token revocations: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// ListRevocations returns both revocation tables newest first, for the CLI
// list command. The blacklist is capped at the 100 most recent rows: an
// operator inspecting a large leak needs the recent entries, not the archive.
func (s *Store) ListRevocations(ctx context.Context) ([]RevokedToken, []UserRevocation, error) {
	var tokens []RevokedToken
	if err := s.db.WithContext(ctx).Order("revoked_at DESC").Limit(100).Find(&tokens).Error; err != nil {
		return nil, nil, fmt.Errorf("list revoked tokens: %w", err)
	}
	var users []UserRevocation
	if err := s.db.WithContext(ctx).Order("revoked_at DESC").Find(&users).Error; err != nil {
		return nil, nil, fmt.Errorf("list user revocations: %w", err)
	}
	return tokens, users, nil
}
