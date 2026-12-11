package harness

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Memory is the harness-managed long-horizon memory: the plan, the progress
// register, the checkpoints and the sub-agent results, all externalised to a
// StateStore so a context reset cannot lose them.
//
// It is a repository, not a cache: every read goes to the store. The in-process
// copy exists only for the duration of one call, which is what keeps the harness
// stateless.
type Memory struct {
	store StateStore
	now   func() time.Time
}

// NewMemory builds a memory over a store.
func NewMemory(store StateStore) *Memory {
	if store == nil {
		store = NewMemoryStore()
	}
	return &Memory{store: store, now: time.Now}
}

// Load reads one session's state, creating an empty one when the store has never
// seen the id. Creation is lazy on purpose: a fresh session should not need a
// write before it has anything to remember.
func (m *Memory) Load(ctx context.Context, sessionID string) (SessionState, error) {
	state, err := m.store.Load(ctx, sessionID)
	if errors.Is(err, ErrStateNotFound) {
		return SessionState{ID: sessionID}, nil
	}
	if err != nil {
		return SessionState{}, err
	}
	return state, nil
}

// Update applies fn to the stored state under optimistic concurrency: on a stale
// epoch it reloads once and retries, because the conflicting writer is a peer
// harness, not a bug.
func (m *Memory) Update(ctx context.Context, sessionID string, fn func(*SessionState) error) (SessionState, error) {
	for attempt := 0; attempt < 3; attempt++ {
		state, err := m.Load(ctx, sessionID)
		if err != nil {
			return SessionState{}, err
		}
		if err := fn(&state); err != nil {
			return SessionState{}, err
		}
		saved, err := m.store.Save(ctx, state)
		if err == nil {
			return saved, nil
		}
		if !errors.Is(err, ErrStaleWrite) {
			return SessionState{}, err
		}
	}
	return SessionState{}, fmt.Errorf("%w: gave up after retries", ErrStaleWrite)
}

// SetPlan replaces the plan and bumps its revision.
func (m *Memory) SetPlan(ctx context.Context, sessionID string, plan Plan) (SessionState, error) {
	return m.Update(ctx, sessionID, func(state *SessionState) error {
		if strings.TrimSpace(plan.Goal) == "" {
			return errors.New("harness: plan goal is required")
		}
		plan.Revision++
		plan.Updated = m.now().UTC()
		state.Plan = plan
		return nil
	})
}

// AdvanceStep marks a step's status and records it as the current step.
func (m *Memory) AdvanceStep(ctx context.Context, sessionID, stepID, status, notes string) (SessionState, error) {
	return m.Update(ctx, sessionID, func(state *SessionState) error {
		found := false
		for index := range state.Plan.Steps {
			if state.Plan.Steps[index].ID != stepID {
				continue
			}
			state.Plan.Steps[index].Status = status
			if notes != "" {
				state.Plan.Steps[index].Notes = notes
			}
			found = true
			break
		}
		if !found {
			return fmt.Errorf("harness: step %q is not in the plan", stepID)
		}
		state.Plan.Revision++
		state.Plan.Updated = m.now().UTC()
		state.Progress.StepID = stepID
		state.Progress.Summary = notes
		state.Progress.Heartbeat = m.now().UTC()
		state.Progress.Updated = state.Progress.Heartbeat
		return nil
	})
}

// RecordProgress is the cheap "still alive" write a running task makes. It is the
// signal the watchdog reads: no heartbeat and no step change means stalled.
func (m *Memory) RecordProgress(ctx context.Context, sessionID, summary string) (SessionState, error) {
	return m.Update(ctx, sessionID, func(state *SessionState) error {
		state.Progress.Summary = summary
		state.Progress.Updated = m.now().UTC()
		state.Progress.Heartbeat = state.Progress.Updated
		return nil
	})
}

// AddCheckpoint records a rollback point. The commit is whatever the executor
// produced (a git sha, a snapshot id); the harness only needs it to be resumable.
func (m *Memory) AddCheckpoint(ctx context.Context, sessionID string, checkpoint Checkpoint) (SessionState, error) {
	return m.Update(ctx, sessionID, func(state *SessionState) error {
		if checkpoint.ID == "" {
			state.Progress.Attempts++
			checkpoint.ID = fmt.Sprintf("ckpt-%d-%d", m.now().UnixNano(), state.Progress.Attempts)
		}
		checkpoint.CreatedAt = m.now().UTC()
		state.Checkpoints = append(state.Checkpoints, checkpoint)
		// Keep the list bounded: a recovery only ever needs the recent points.
		const maxCheckpoints = 32
		if len(state.Checkpoints) > maxCheckpoints {
			state.Checkpoints = state.Checkpoints[len(state.Checkpoints)-maxCheckpoints:]
		}
		return nil
	})
}

// RollbackTo moves the progress register back to a checkpoint and returns it. The
// caller (the watchdog or the agent) is responsible for restoring code state to the
// recorded commit.
func (m *Memory) RollbackTo(ctx context.Context, sessionID, checkpointID string) (Checkpoint, error) {
	var restored Checkpoint
	_, err := m.Update(ctx, sessionID, func(state *SessionState) error {
		index := -1
		for i, checkpoint := range state.Checkpoints {
			if checkpoint.ID == checkpointID {
				index = i
				break
			}
		}
		if index < 0 {
			return fmt.Errorf("harness: checkpoint %q not found", checkpointID)
		}
		restored = state.Checkpoints[index]
		// Drop everything after the restored point: those are the steps the
		// rolled-back attempt produced.
		state.Checkpoints = state.Checkpoints[:index+1]
		state.Progress.StepID = restored.StepID
		state.Progress.Summary = "rolled back to " + restored.ID
		state.Progress.Updated = m.now().UTC()
		state.Progress.Heartbeat = state.Progress.Updated
		return nil
	})
	return restored, err
}

// RecordSubAgent stores what a sub-agent concluded, so a resumed session does not
// pay for the same decomposition twice.
func (m *Memory) RecordSubAgent(ctx context.Context, sessionID string, result SubAgentResult) (SessionState, error) {
	return m.Update(ctx, sessionID, func(state *SessionState) error {
		if strings.TrimSpace(result.Name) == "" {
			return errors.New("harness: sub-agent name is required")
		}
		result.CreatedAt = m.now().UTC()
		// One entry per sub-agent name: the latest conclusion wins, which is what
		// a resumed session wants to read.
		for index := range state.SubAgents {
			if state.SubAgents[index].Name == result.Name {
				state.SubAgents[index] = result
				return nil
			}
		}
		state.SubAgents = append(state.SubAgents, result)
		return nil
	})
}

// LatestCheckpoint returns the most recent rollback point, or false when the
// session has none.
func LatestCheckpoint(state SessionState) (Checkpoint, bool) {
	if len(state.Checkpoints) == 0 {
		return Checkpoint{}, false
	}
	return state.Checkpoints[len(state.Checkpoints)-1], true
}

// --- context window management ------------------------------------------------

// ContextItem is one piece of context. Inline items are always rendered into the
// prompt; on-demand items are addressable but loaded only when the model asks, which
// is how a long session fits in a window.
type ContextItem struct {
	Key     string
	Summary string
	Body    string
	// Inline pins the item into the prompt. Pin only what a turn cannot reason
	// without: the goal, the current step, the last error.
	Inline bool
	// Tokens is the estimated size, used for the budget.
	Tokens int
	// LoadedAt is when an on-demand item was last read into the window, so
	// eviction can prefer the cold ones.
	LoadedAt time.Time
}

// ContextWindow is the cache half of "context as cache": a bounded set of items
// where pinned items always render and the rest compete for the remaining budget.
type ContextWindow struct {
	budget int
	items  map[string]*ContextItem
	now    func() time.Time
}

// NewContextWindow builds a window with an estimated token budget.
func NewContextWindow(budget int) *ContextWindow {
	if budget <= 0 {
		budget = 8000
	}
	return &ContextWindow{budget: budget, items: make(map[string]*ContextItem), now: time.Now}
}

// Put adds or replaces an item.
func (w *ContextWindow) Put(item ContextItem) {
	if item.Key == "" {
		return
	}
	if item.Tokens <= 0 {
		item.Tokens = estimateTokens(item.Summary + item.Body)
	}
	w.items[item.Key] = &item
}

// Pin marks an item as always-inline.
func (w *ContextWindow) Pin(key string) {
	if item, ok := w.items[key]; ok {
		item.Inline = true
	}
}

// Forget drops an item. A dropped item is still recoverable from the harness
// memory: the window is a cache, and eviction is safe by construction.
func (w *ContextWindow) Forget(key string) { delete(w.items, key) }

// Load marks an on-demand item as read now, which protects it from eviction for a
// while.
func (w *ContextWindow) Load(key string) (ContextItem, bool) {
	item, ok := w.items[key]
	if !ok {
		return ContextItem{}, false
	}
	item.LoadedAt = w.now()
	return *item, true
}

// Render returns the inline items within budget, evicting cold on-demand items
// first. It reports what was dropped so the caller can log the truncation instead of
// silently losing context.
func (w *ContextWindow) Render() (inline []ContextItem, dropped []string) {
	keys := make([]string, 0, len(w.items))
	for key := range w.items {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	used := 0
	for _, key := range keys {
		item := w.items[key]
		if !item.Inline {
			continue
		}
		if used+item.Tokens > w.budget && len(inline) > 0 {
			// A pinned item that does not fit is dropped rather than blowing the
			// budget; Render reports it.
			dropped = append(dropped, key)
			continue
		}
		inline = append(inline, *item)
		used += item.Tokens
	}
	return inline, dropped
}

// Evict drops cold on-demand items until the total size fits the budget.
func (w *ContextWindow) Evict() []string {
	type candidate struct {
		key      string
		tokens   int
		loadedAt time.Time
	}
	candidates := make([]candidate, 0, len(w.items))
	total := 0
	for key, item := range w.items {
		total += item.Tokens
		if !item.Inline {
			candidates = append(candidates, candidate{key: key, tokens: item.Tokens, loadedAt: item.LoadedAt})
		}
	}
	if total <= w.budget {
		return nil
	}
	// Coldest first: an item nobody touched is the cheapest to drop and the most
	// likely to be a leftover.
	sort.Slice(candidates, func(a, b int) bool {
		return candidates[a].loadedAt.Before(candidates[b].loadedAt)
	})
	var dropped []string
	for _, entry := range candidates {
		if total <= w.budget {
			break
		}
		delete(w.items, entry.key)
		dropped = append(dropped, entry.key)
		total -= entry.tokens
	}
	return dropped
}

// Size reports the total estimated tokens held.
func (w *ContextWindow) Size() int {
	total := 0
	for _, item := range w.items {
		total += item.Tokens
	}
	return total
}

// estimateTokens approximates the token count of mixed Chinese/English text: one
// token per CJK rune and one per four ASCII bytes is close enough for a budget, and
// consistent with how the IM word budget counts.
func estimateTokens(text string) int {
	tokens := 0
	asciiRun := 0
	for _, r := range text {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF, r >= 0x3040 && r <= 0x30FF, r >= 0xAC00 && r <= 0xD7AF:
			tokens++
		case r < 0x80:
			asciiRun++
			if asciiRun == 4 {
				tokens++
				asciiRun = 0
			}
		default:
			tokens++
		}
	}
	if asciiRun > 0 {
		tokens++
	}
	return tokens
}

// RestartSession is the recovery the watchdog applies to a stalled session: return to
// the last checkpoint if there is one, otherwise take the session off the "running"
// hook so it is not reported again while it is being handled.
//
// It reports the checkpoint it rolled back to, if any: the caller's next step (a
// device-side git reset, a fresh task) depends on knowing what was restored.
func (m *Memory) RestartSession(ctx context.Context, sessionID, reason string) (Checkpoint, bool, error) {
	state, err := m.Load(ctx, sessionID)
	if err != nil {
		return Checkpoint{}, false, err
	}
	if checkpoint, ok := LatestCheckpoint(state); ok {
		restored, rollbackErr := m.RollbackTo(ctx, sessionID, checkpoint.ID)
		if rollbackErr != nil {
			return Checkpoint{}, false, rollbackErr
		}
		return restored, true, nil
	}
	if _, err := m.RecordProgress(ctx, sessionID, "recovered: "+reason); err != nil {
		return Checkpoint{}, false, err
	}
	return Checkpoint{}, false, nil
}

// RunningSessions reports which sessions look actively in progress. "Active" means the
// plan has a step in the active state: a heartbeat alone is not enough, because the
// heartbeat of a finished session is naturally old.
func (m *Memory) RunningSessions(ctx context.Context, sessionIDs []string) []ProgressSnapshot {
	snapshots := make([]ProgressSnapshot, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		state, err := m.Load(ctx, id)
		if err != nil {
			continue
		}
		running := false
		for _, step := range state.Plan.Steps {
			if step.Status == "active" {
				running = true
				break
			}
		}
		if !running {
			continue
		}
		snapshots = append(snapshots, ProgressSnapshot{
			SessionID: state.ID,
			Heartbeat: state.Progress.Heartbeat,
			Running:   true,
		})
	}
	return snapshots
}

// ProgressSnapshot is one session's liveness, as the watchdog's progress probe reads
// it. It lives here so the probe does not need to know the state shape.
type ProgressSnapshot struct {
	SessionID string
	TaskID    string
	Running   bool
	Heartbeat time.Time
}
