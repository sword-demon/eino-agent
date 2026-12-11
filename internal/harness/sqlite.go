package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite" // registers the "sqlite" database/sql driver
)

// SessionLister is the optional half of a StateStore that can enumerate sessions.
//
// It is separate from StateStore on purpose: load/save is all the harness needs, and
// an object store that cannot list cheaply should not have to. The watchdog is the
// consumer — it needs to know which sessions exist before it can ask about their
// progress.
type SessionLister interface {
	Sessions(ctx context.Context) ([]string, error)
}

// SQLiteStore is a StateStore over one SQLite file. It is the deployment shape the
// split is for: point several harness instances at the same database and none of them
// owns the session state.
//
// Save is a single transaction that reads and writes the epoch, so two instances
// writing the same session cannot both win.
type SQLiteStore struct {
	db  *sql.DB
	now func() time.Time
}

// NewSQLiteStore opens (and migrates) the database.
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("harness: sqlite path is required")
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("harness: open state database: %w", err)
	}
	// A single connection keeps the write path serialised; the harness writes one
	// session at a time and correctness beats concurrency here.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS harness_session_state (
			id         TEXT PRIMARY KEY,
			epoch      INTEGER NOT NULL,
			payload    BLOB NOT NULL,
			updated_at TEXT NOT NULL
		)`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("harness: migrate state table: %w", err)
	}
	return &SQLiteStore{db: db, now: time.Now}, nil
}

// Close releases the database handle.
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Load implements StateStore.
func (s *SQLiteStore) Load(ctx context.Context, sessionID string) (SessionState, error) {
	var payload []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT payload FROM harness_session_state WHERE id = ?`, sessionID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionState{}, ErrStateNotFound
	}
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: read state: %w", err)
	}
	var state SessionState
	if err := json.Unmarshal(payload, &state); err != nil {
		return SessionState{}, fmt.Errorf("harness: decode state: %w", err)
	}
	return state, nil
}

// Save implements StateStore with an epoch check inside one transaction.
func (s *SQLiteStore) Save(ctx context.Context, state SessionState) (SessionState, error) {
	if strings.TrimSpace(state.ID) == "" {
		return SessionState{}, errors.New("harness: session id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: begin save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var storedEpoch int64
	err = tx.QueryRowContext(ctx,
		`SELECT epoch FROM harness_session_state WHERE id = ?`, state.ID).Scan(&storedEpoch)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		storedEpoch = 0
	case err != nil:
		return SessionState{}, fmt.Errorf("harness: read epoch: %w", err)
	}
	if storedEpoch != state.Epoch {
		return SessionState{}, fmt.Errorf("%w: stored epoch %d, write epoch %d",
			ErrStaleWrite, storedEpoch, state.Epoch)
	}

	state.Epoch = storedEpoch + 1
	state.UpdatedAt = s.now().UTC()
	payload, err := json.Marshal(state)
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: encode state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO harness_session_state (id, epoch, payload, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			epoch = excluded.epoch,
			payload = excluded.payload,
			updated_at = excluded.updated_at`,
		state.ID, state.Epoch, payload, state.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
		return SessionState{}, fmt.Errorf("harness: write state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SessionState{}, fmt.Errorf("harness: commit state: %w", err)
	}
	return state, nil
}

// Delete implements StateStore.
func (s *SQLiteStore) Delete(ctx context.Context, sessionID string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM harness_session_state WHERE id = ?`, sessionID); err != nil {
		return fmt.Errorf("harness: delete state: %w", err)
	}
	return nil
}

// Sessions implements SessionLister.
func (s *SQLiteStore) Sessions(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM harness_session_state ORDER BY updated_at DESC LIMIT 500`)
	if err != nil {
		return nil, fmt.Errorf("harness: list sessions: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("harness: scan session: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
