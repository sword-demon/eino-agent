// Package harness separates what a long-running agent knows from where it runs.
//
// Two properties matter here and neither is satisfied by an in-process agent:
//
//   - The harness holds no session state between calls. Everything a turn needs is
//     loaded from a StateStore by key and written back before the call returns, so
//     a restart, a redeploy or a move to another machine changes nothing.
//   - Execution is a separate resource. A task is queued for a device and leased by
//     that device when it is online, which is what makes an intermittently
//     connected device usable at all.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrStateNotFound reports a session the store has never seen.
var ErrStateNotFound = errors.New("harness: session state not found")

// PlanStep is one step of a long-horizon plan. The plan is a document, not a
// program: it is read and edited by the agent between turns.
type PlanStep struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // pending | active | done | blocked
	Notes  string `json:"notes,omitempty"`
}

// Plan is the externalised plan of one session.
type Plan struct {
	Goal     string     `json:"goal"`
	Steps    []PlanStep `json:"steps"`
	Revision int        `json:"revision"`
	Updated  time.Time  `json:"updated_at"`
}

// Progress is the externalised "where am I" record. It exists because a context
// window is a cache, not a ledger: after a reset, this file is the truth.
type Progress struct {
	StepID    string    `json:"step_id,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Attempts  int       `json:"attempts"`
	Updated   time.Time `json:"updated_at"`
	Heartbeat time.Time `json:"heartbeat"`
}

// Checkpoint is one rollback point. Git is the natural backing store for code
// state; Commit is what the harness records so a recovery can return to it.
type Checkpoint struct {
	ID        string    `json:"id"`
	Commit    string    `json:"commit,omitempty"`
	Label     string    `json:"label,omitempty"`
	StepID    string    `json:"step_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SubAgentResult is the externalised decomposition result of one sub-agent run.
// Keeping it here means a resumed session does not have to re-run the sub-agent to
// remember what it concluded.
type SubAgentResult struct {
	Name      string    `json:"name"`
	TaskID    string    `json:"task_id,omitempty"`
	Summary   string    `json:"summary"`
	Artifacts []string  `json:"artifacts,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SessionState is the whole durable state of one session. A harness loads it,
// works on it, and writes it back; nothing about it lives in the process.
type SessionState struct {
	ID          string           `json:"id"`
	Version     int64            `json:"version"`
	Plan        Plan             `json:"plan"`
	Progress    Progress         `json:"progress"`
	Steps       []PlanStep       `json:"steps,omitempty"`
	Checkpoints []Checkpoint     `json:"checkpoints,omitempty"`
	SubAgents   []SubAgentResult `json:"subagents,omitempty"`
	// DeviceID is the execution target the session currently prefers. It is a
	// preference, not a lease: the scheduler may move the session when that device
	// is offline.
	DeviceID string `json:"device_id,omitempty"`
	// Epoch guards against a stale writer overwriting a newer state. A store must
	// reject a save whose Epoch is not the loaded one (optimistic concurrency).
	Epoch     int64     `json:"epoch"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Clone returns a deep copy, so a caller cannot mutate stored state through a
// shared slice.
func (s SessionState) Clone() SessionState {
	data, err := json.Marshal(s)
	if err != nil {
		return s
	}
	var clone SessionState
	if err := json.Unmarshal(data, &clone); err != nil {
		return s
	}
	return clone
}

// StateStore is the storage half of the split. Implementations may be local files,
// a database row, or a cloud object store; the harness only requires Load and Save
// keyed by session id.
type StateStore interface {
	Load(ctx context.Context, sessionID string) (SessionState, error)
	// Save writes state and must reject a stale write: when state.Epoch does not
	// match the stored epoch, return ErrStaleWrite. This is what keeps two harness
	// instances from silently clobbering each other.
	Save(ctx context.Context, state SessionState) (SessionState, error)
	Delete(ctx context.Context, sessionID string) error
}

// ErrStaleWrite reports that another writer advanced the state first.
var ErrStaleWrite = errors.New("harness: stale state write")

// FileStore is a durable StateStore over one directory: one JSON file per session,
// written atomically (temp file + rename). It is deliberately boring — the point of
// the interface is that a cloud store can replace it without touching the harness.
type FileStore struct {
	dir string
	mu  sync.Mutex
	now func() time.Time
}

// NewFileStore creates the directory if needed.
func NewFileStore(dir string) (*FileStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("harness: state directory is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("harness: create state directory: %w", err)
	}
	return &FileStore{dir: dir, now: time.Now}, nil
}

// path maps a session id to a file name. The id is sanitised because it may come
// from an event's metadata.
func (s *FileStore) path(sessionID string) (string, error) {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-' || r == '_' || r == '.':
			return r
		default:
			return '_'
		}
	}, strings.TrimSpace(sessionID))
	// A leading dot would create a hidden file and can produce ".." names; strip
	// them so the sanitised id is always a plain visible file name.
	safe = strings.TrimLeft(safe, ".")
	if safe == "" {
		return "", errors.New("harness: session id is required")
	}
	return filepath.Join(s.dir, safe+".json"), nil
}

// Load implements StateStore.
func (s *FileStore) Load(ctx context.Context, sessionID string) (SessionState, error) {
	if err := ctx.Err(); err != nil {
		return SessionState{}, err
	}
	path, err := s.path(sessionID)
	if err != nil {
		return SessionState{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return SessionState{}, ErrStateNotFound
	}
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: read state: %w", err)
	}
	var state SessionState
	if err := json.Unmarshal(data, &state); err != nil {
		return SessionState{}, fmt.Errorf("harness: decode state: %w", err)
	}
	return state, nil
}

// Sessions implements SessionLister: it lists the state files by id. A watchdog
// needs this to ask about progress without a separate registry of sessions.
func (s *FileStore) Sessions(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("harness: list state directory: %w", err)
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	return ids, nil
}

// Save implements StateStore with optimistic concurrency on Epoch.
func (s *FileStore) Save(ctx context.Context, state SessionState) (SessionState, error) {
	if err := ctx.Err(); err != nil {
		return SessionState{}, err
	}
	path, err := s.path(state.ID)
	if err != nil {
		return SessionState{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current := SessionState{}
	if data, readErr := os.ReadFile(path); readErr == nil {
		_ = json.Unmarshal(data, &current)
	}
	if current.Epoch != state.Epoch {
		return SessionState{}, fmt.Errorf("%w: stored epoch %d, write epoch %d",
			ErrStaleWrite, current.Epoch, state.Epoch)
	}

	state.Epoch = current.Epoch + 1
	state.UpdatedAt = s.now().UTC()

	data, err := json.Marshal(state)
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: encode state: %w", err)
	}
	temp, err := os.CreateTemp(s.dir, ".state-*")
	if err != nil {
		return SessionState{}, fmt.Errorf("harness: temp file: %w", err)
	}
	tempName := temp.Name()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempName)
		return SessionState{}, fmt.Errorf("harness: write state: %w", err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return SessionState{}, fmt.Errorf("harness: close state: %w", err)
	}
	// Rename is atomic on the same filesystem, so a reader sees either the old
	// state or the new one, never a partial file.
	if err := os.Rename(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return SessionState{}, fmt.Errorf("harness: commit state: %w", err)
	}
	return state, nil
}

// Sessions implements SessionLister.
func (s *MemoryStore) Sessions(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.states))
	for id := range s.states {
		ids = append(ids, id)
	}
	return ids, nil
}

// Delete implements StateStore.
func (s *FileStore) Delete(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.path(sessionID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// MemoryStore is the in-memory StateStore: useful for tests and for a harness that
// genuinely has nothing to persist.
type MemoryStore struct {
	mu     sync.Mutex
	states map[string]SessionState
	now    func() time.Time
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{states: make(map[string]SessionState), now: time.Now}
}

// Load implements StateStore.
func (s *MemoryStore) Load(ctx context.Context, sessionID string) (SessionState, error) {
	if err := ctx.Err(); err != nil {
		return SessionState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[sessionID]
	if !ok {
		return SessionState{}, ErrStateNotFound
	}
	return state.Clone(), nil
}

// Save implements StateStore.
func (s *MemoryStore) Save(ctx context.Context, state SessionState) (SessionState, error) {
	if err := ctx.Err(); err != nil {
		return SessionState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.states[state.ID]
	if current.Epoch != state.Epoch {
		return SessionState{}, fmt.Errorf("%w: stored epoch %d, write epoch %d",
			ErrStaleWrite, current.Epoch, state.Epoch)
	}
	state.Epoch = current.Epoch + 1
	state.UpdatedAt = s.now().UTC()
	s.states[state.ID] = state.Clone()
	return state, nil
}

// Delete implements StateStore.
func (s *MemoryStore) Delete(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, sessionID)
	return nil
}
