package harness

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFileStoreRoundTripAndEpoch(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	if _, err := store.Load(ctx, "s1"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("Load on empty store = %v, want ErrStateNotFound", err)
	}

	saved, err := store.Save(ctx, SessionState{ID: "s1", Plan: Plan{Goal: "ship"}})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.Epoch != 1 {
		t.Fatalf("epoch = %d, want 1", saved.Epoch)
	}

	loaded, err := store.Load(ctx, "s1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Plan.Goal != "ship" || loaded.Epoch != 1 {
		t.Fatalf("loaded = %+v, want the saved state", loaded)
	}

	// A stale writer (same epoch as before) must be rejected, not silently applied.
	if _, err := store.Save(ctx, SessionState{ID: "s1", Plan: Plan{Goal: "clobber"}}); !errors.Is(err, ErrStaleWrite) {
		t.Fatalf("stale Save = %v, want ErrStaleWrite", err)
	}

	loaded.Plan.Goal = "ship v2"
	if _, err := store.Save(ctx, loaded); err != nil {
		t.Fatalf("Save at current epoch: %v", err)
	}
	final, _ := store.Load(ctx, "s1")
	if final.Plan.Goal != "ship v2" || final.Epoch != 2 {
		t.Fatalf("final = %+v, want v2 at epoch 2", final)
	}
}

func TestFileStoreRejectsTraversalInSessionID(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	// A session id from event metadata must not be able to leave the directory.
	if _, err := store.Save(ctx, SessionState{ID: "../../etc/passwd"}); err != nil {
		t.Fatalf("Save with a hostile id: %v", err)
	}
	entries, err := readDirNames(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %v, want exactly one state file", entries)
	}
	if strings.ContainsAny(entries[0], `/\`) {
		t.Fatalf("file name %q kept a path separator", entries[0])
	}
	if strings.HasPrefix(entries[0], ".") {
		t.Fatalf("file name %q is hidden", entries[0])
	}
}

// TestMemoryUpdateRetriesOnStaleWriter: two harness instances over one store must
// not lose each other's writes; the loser retries instead of failing the turn.
func TestMemoryUpdateRetriesOnStaleWriter(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	memory := NewMemory(store)

	state, err := memory.SetPlan(ctx, "s1", Plan{Goal: "goal", Steps: []PlanStep{{ID: "1", Title: "a"}}})
	if err != nil {
		t.Fatalf("SetPlan: %v", err)
	}

	// A peer harness loads the same state and writes first, advancing the epoch.
	peer := state.Clone()
	peer.DeviceID = "device-b"
	if _, err := store.Save(ctx, peer); err != nil {
		t.Fatalf("peer Save: %v", err)
	}

	// Our update is now stale; it must retry and land on top of the peer's write.
	updated, err := memory.RecordProgress(ctx, "s1", "still going")
	if err != nil {
		t.Fatalf("RecordProgress after a peer write: %v", err)
	}
	if updated.Progress.Summary != "still going" {
		t.Fatalf("summary = %q", updated.Progress.Summary)
	}
	if updated.DeviceID != "device-b" {
		t.Fatalf("peer's placement was lost: %+v", updated)
	}
}

func TestMemoryPlanStepAndRollback(t *testing.T) {
	ctx := context.Background()
	memory := NewMemory(NewMemoryStore())

	if _, err := memory.SetPlan(ctx, "s1", Plan{
		Goal:  "migrate",
		Steps: []PlanStep{{ID: "1", Title: "read"}, {ID: "2", Title: "write"}},
	}); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	if _, err := memory.AdvanceStep(ctx, "s1", "1", "done", "read the schema"); err != nil {
		t.Fatalf("AdvanceStep: %v", err)
	}
	state, err := memory.AddCheckpoint(ctx, "s1", Checkpoint{Commit: "abc123", Label: "after read", StepID: "1"})
	if err != nil {
		t.Fatalf("AddCheckpoint: %v", err)
	}
	checkpoint, ok := LatestCheckpoint(state)
	if !ok || checkpoint.Commit != "abc123" {
		t.Fatalf("latest checkpoint = %+v, want the one just added", checkpoint)
	}

	if _, err := memory.AdvanceStep(ctx, "s1", "2", "active", "writing"); err != nil {
		t.Fatalf("AdvanceStep: %v", err)
	}
	restored, err := memory.RollbackTo(ctx, "s1", checkpoint.ID)
	if err != nil {
		t.Fatalf("RollbackTo: %v", err)
	}
	if restored.Commit != "abc123" {
		t.Fatalf("restored commit = %q", restored.Commit)
	}
	after, _ := memory.Load(ctx, "s1")
	if after.Progress.StepID != "1" {
		t.Fatalf("progress step = %q, want the checkpoint's step", after.Progress.StepID)
	}
	if len(after.Checkpoints) != 1 {
		t.Fatalf("checkpoints = %d, want the rolled-back list truncated", len(after.Checkpoints))
	}
	if _, err := memory.AdvanceStep(ctx, "s1", "9", "done", ""); err == nil {
		t.Fatal("AdvanceStep accepted a step outside the plan")
	}
}

func TestMemoryRecordsSubAgentOncePerName(t *testing.T) {
	ctx := context.Background()
	memory := NewMemory(NewMemoryStore())
	for _, summary := range []string{"first pass", "second pass"} {
		if _, err := memory.RecordSubAgent(ctx, "s1", SubAgentResult{Name: "scout", Summary: summary}); err != nil {
			t.Fatalf("RecordSubAgent: %v", err)
		}
	}
	state, err := memory.Load(ctx, "s1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(state.SubAgents) != 1 || state.SubAgents[0].Summary != "second pass" {
		t.Fatalf("sub-agents = %+v, want one entry holding the latest conclusion", state.SubAgents)
	}
}

// TestContextWindowPinsAndEvicts: the window is a cache — pinned items always render,
// on-demand items compete and the coldest goes first.
func TestContextWindowPinsAndEvicts(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	window := NewContextWindow(100)
	window.now = func() time.Time { return now }

	window.Put(ContextItem{Key: "goal", Summary: "goal", Tokens: 10, Inline: true})
	window.Put(ContextItem{Key: "plan", Summary: "plan", Tokens: 20, Inline: true})
	window.Put(ContextItem{Key: "old-log", Summary: "log", Tokens: 50})
	window.Put(ContextItem{Key: "new-log", Summary: "log", Tokens: 50})

	if _, ok := window.Load("old-log"); !ok {
		t.Fatal("on-demand item missing")
	}
	now = now.Add(time.Minute)
	if _, ok := window.Load("new-log"); !ok {
		t.Fatal("on-demand item missing")
	}

	dropped := window.Evict()
	if len(dropped) == 0 {
		t.Fatal("Evict dropped nothing despite being over budget")
	}
	// The older on-demand item goes first; the pinned items stay.
	if dropped[0] != "old-log" {
		t.Fatalf("dropped = %v, want the coldest on-demand item first", dropped)
	}
	inline, _ := window.Render()
	if len(inline) != 2 {
		t.Fatalf("inline = %d, want the two pinned items", len(inline))
	}
}

func TestContextWindowRenderRespectsBudget(t *testing.T) {
	window := NewContextWindow(30)
	window.Put(ContextItem{Key: "a", Tokens: 20, Inline: true})
	window.Put(ContextItem{Key: "b", Tokens: 20, Inline: true})
	inline, dropped := window.Render()
	if len(inline) != 1 || len(dropped) != 1 {
		t.Fatalf("inline=%d dropped=%v, want one of each", len(inline), dropped)
	}
}

func TestQueueLeaseAckAndExpiry(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	queue := NewQueue(8)
	queue.now = func() time.Time { return now }

	device := Device{ID: "laptop", Kind: DeviceLocal, LeaseTTL: time.Minute, LastSeen: now}
	task, err := queue.Enqueue(Task{SessionID: "s1", Kind: "repro"})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	leased := queue.Lease(device, 1)
	if len(leased) != 1 || leased[0].ID != task.ID {
		t.Fatalf("leased = %+v, want the queued task", leased)
	}
	if leased[0].Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", leased[0].Attempts)
	}
	// A second device sees nothing: the task is leased.
	if other := queue.Lease(Device{ID: "desktop", LeaseTTL: time.Minute, LastSeen: now}, 1); len(other) != 0 {
		t.Fatalf("a leased task was handed to another device: %+v", other)
	}

	// The device dies without acking. After the lease expires the task returns.
	now = now.Add(2 * time.Minute)
	if again := queue.Lease(Device{ID: "desktop", LeaseTTL: time.Minute, LastSeen: now}, 1); len(again) != 1 {
		t.Fatalf("expired lease was not reclaimed: %+v", again)
	}

	// A wrong lease id cannot close the task.
	if err := queue.Ack(task.ID, "lease-other", false); err == nil {
		t.Fatal("Ack accepted a foreign lease id")
	}
}

func TestQueueHonoursRequirementsAndPriority(t *testing.T) {
	queue := NewQueue(8)
	queue.Enqueue(Task{Kind: "low", Priority: 1})
	queue.Enqueue(Task{Kind: "high", Priority: 9})
	queue.Enqueue(Task{Kind: "docker-only", Priority: 5, Requirements: []string{"docker"}})

	plain := queue.Lease(Device{ID: "plain", LeaseTTL: time.Minute, LastSeen: time.Now()}, 2)
	if len(plain) != 2 {
		t.Fatalf("leased %d tasks, want 2", len(plain))
	}
	if plain[0].Kind != "high" {
		t.Fatalf("first lease = %q, want the highest priority", plain[0].Kind)
	}
	for _, task := range plain {
		if task.Kind == "docker-only" {
			t.Fatal("a task was leased to a device without its capability")
		}
	}

	withDocker := queue.Lease(Device{ID: "docker", LeaseTTL: time.Minute, LastSeen: time.Now(), Capabilities: []string{"docker"}}, 1)
	if len(withDocker) != 1 || withDocker[0].Kind != "docker-only" {
		t.Fatalf("capable device leased %+v", withDocker)
	}
}

// TestIntermittentDeviceGetsWorkWhenItReturns is the "间歇在线设备" requirement: the
// task waits for the device instead of being lost or pushed into the void.
func TestIntermittentDeviceGetsWorkWhenItReturns(t *testing.T) {
	ctx := context.Background()
	registry := NewRegistry()
	executor := NewQueueExecutor(NewQueue(8), registry)

	// The device is known but offline (never checked in).
	registry.Register(Device{ID: "field-laptop", Kind: DeviceLocal, LeaseTTL: 30 * time.Second})

	queued, err := executor.Submit(ctx, "s1", Task{Kind: "repro", DeviceID: "field-laptop"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if queued.PinnedTo != "field-laptop" {
		t.Fatalf("pin = %q, want the preferred device", queued.PinnedTo)
	}

	// Another device must not be able to take a task pinned to the laptop.
	registry.Register(Device{ID: "desktop", Kind: DeviceLocal, LeaseTTL: time.Minute})
	if stolen, _ := executor.Lease(ctx, Device{ID: "desktop", LeaseTTL: time.Minute, LastSeen: time.Now()}, 1); len(stolen) != 0 {
		t.Fatalf("a task pinned to the laptop was taken by %q", stolen[0].DeviceID)
	}

	// Offline: nothing is leased, but the work stays queued.
	if leased, _ := executor.Lease(ctx, Device{ID: "field-laptop", LeaseTTL: time.Second}, 1); len(leased) != 0 {
		t.Fatalf("an offline device leased %d task(s)", len(leased))
	}
	if pending := executor.Queue().Pending(); pending != 1 {
		t.Fatalf("pending = %d, want the task to wait", pending)
	}

	// Online: the lease is served.
	registry.Heartbeat("field-laptop", DeviceLocal)
	leased, err := executor.Lease(ctx, Device{ID: "field-laptop", Kind: DeviceLocal, LeaseTTL: time.Minute, LastSeen: time.Now()}, 1)
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if len(leased) != 1 || leased[0].ID != queued.ID {
		t.Fatalf("leased = %+v, want the waiting task", leased)
	}
}

func TestHarnessStartTaskHoldsNoState(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	harness := NewHarness(store, NewQueueExecutor(nil, nil))

	if _, _, err := harness.StartTask(ctx, "s1", Task{Kind: "repro"}); err != nil {
		t.Fatalf("StartTask: %v", err)
	}

	// A second harness over the same store — a different process, in production —
	// sees the progress the first one wrote.
	other := NewHarness(store, NewQueueExecutor(nil, nil))
	state, err := other.Memory().Load(ctx, "s1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !strings.Contains(state.Progress.Summary, "starting repro") {
		t.Fatalf("progress = %q, want the write from the first harness", state.Progress.Summary)
	}
}

// readDirNames lists a directory's entries (test helper).
func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

// TestRestartSessionRollsBackToCheckpoint: the watchdog's recovery must return the
// session to a known-good step, not just clear a flag.
func TestRestartSessionRollsBackToCheckpoint(t *testing.T) {
	ctx := context.Background()
	memory := NewMemory(NewMemoryStore())

	if _, err := memory.SetPlan(ctx, "s1", Plan{
		Goal:  "migrate",
		Steps: []PlanStep{{ID: "1", Title: "read", Status: "done"}, {ID: "2", Title: "write", Status: "active"}},
	}); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	state, err := memory.AddCheckpoint(ctx, "s1", Checkpoint{Commit: "abc", StepID: "1", Label: "after read"})
	if err != nil {
		t.Fatalf("AddCheckpoint: %v", err)
	}
	checkpoint, _ := LatestCheckpoint(state)

	restored, rolledBack, err := memory.RestartSession(ctx, "s1", "no heartbeat")
	if err != nil {
		t.Fatalf("RestartSession: %v", err)
	}
	if !rolledBack || restored.ID != checkpoint.ID || restored.Commit != "abc" {
		t.Fatalf("restored = %+v rolledBack=%v, want the checkpoint", restored, rolledBack)
	}
	after, _ := memory.Load(ctx, "s1")
	if after.Progress.StepID != "1" {
		t.Fatalf("progress step = %q, want the checkpoint's step", after.Progress.StepID)
	}
}

// TestRestartSessionWithoutCheckpointNudges: with no rollback point the only safe
// recovery is to record a recovery and give the session a fresh heartbeat, so the probe
// does not fire again while it is being handled.
func TestRestartSessionWithoutCheckpointNudges(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	memory := NewMemory(NewMemoryStore())
	memory.now = func() time.Time { return now }

	if _, err := memory.RecordProgress(ctx, "s1", "working"); err != nil {
		t.Fatalf("RecordProgress: %v", err)
	}
	now = now.Add(time.Hour)
	if _, rolledBack, err := memory.RestartSession(ctx, "s1", "stalled"); err != nil || rolledBack {
		t.Fatalf("RestartSession = rolledBack %v, err %v; want a nudge", rolledBack, err)
	}
	state, _ := memory.Load(ctx, "s1")
	if !strings.Contains(state.Progress.Summary, "recovered") {
		t.Fatalf("summary = %q, want the recovery note", state.Progress.Summary)
	}
	if state.Progress.Heartbeat.Before(now) {
		t.Fatalf("heartbeat = %v, want it refreshed", state.Progress.Heartbeat)
	}
}

// TestRunningSessionsFiltersByPlanState: a session with no active step is not "running"
// even if it has an old heartbeat.
func TestRunningSessionsFiltersByPlanState(t *testing.T) {
	ctx := context.Background()
	memory := NewMemory(NewMemoryStore())
	if _, err := memory.SetPlan(ctx, "done", Plan{
		Goal:  "finished",
		Steps: []PlanStep{{ID: "1", Status: "done"}},
	}); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	if _, err := memory.SetPlan(ctx, "busy", Plan{
		Goal:  "working",
		Steps: []PlanStep{{ID: "1", Status: "active"}},
	}); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}

	running := memory.RunningSessions(ctx, []string{"done", "busy"})
	if len(running) != 1 || running[0].SessionID != "busy" {
		t.Fatalf("running = %+v, want only the session with an active step", running)
	}
}
