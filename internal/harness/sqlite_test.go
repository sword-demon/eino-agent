package harness

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// TestSQLiteStoreIsSharedAcrossInstances is the storage-compute split in its deployed
// shape: two harnesses, one database, one session.
func TestSQLiteStoreIsSharedAcrossInstances(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "harness.db")

	first, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer first.Close()

	firstHarness := NewHarness(first, NewQueueExecutor(nil, nil))
	if _, _, err := firstHarness.StartTask(ctx, "s1", Task{Kind: "repro"}); err != nil {
		t.Fatalf("StartTask: %v", err)
	}

	// A second process: its own handle, no shared memory.
	second, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatalf("NewSQLiteStore second: %v", err)
	}
	defer second.Close()

	secondHarness := NewHarness(second, NewQueueExecutor(nil, nil))
	state, err := secondHarness.Memory().Load(ctx, "s1")
	if err != nil {
		t.Fatalf("Load from the second instance: %v", err)
	}
	if state.Progress.Summary == "" {
		t.Fatalf("state = %+v, want the first instance's progress", state)
	}
	if state.Plan.Goal != "" && state.Plan.Revision == 0 {
		t.Fatalf("plan revision lost: %+v", state.Plan)
	}
}

// TestSQLiteStoreRejectsStaleWrite: the same epoch rule as the file store, enforced in
// SQL so it holds across processes rather than within one.
func TestSQLiteStoreRejectsStaleWrite(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	saved, err := store.Save(ctx, SessionState{ID: "s1", Plan: Plan{Goal: "one"}})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if saved.Epoch != 1 {
		t.Fatalf("epoch = %d, want 1", saved.Epoch)
	}
	// A writer holding the old epoch (0) must be refused.
	if _, err := store.Save(ctx, SessionState{ID: "s1", Plan: Plan{Goal: "clobber"}}); !errors.Is(err, ErrStaleWrite) {
		t.Fatalf("stale Save = %v, want ErrStaleWrite", err)
	}
	loaded, err := store.Load(ctx, "s1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Plan.Goal != "one" {
		t.Fatalf("goal = %q, want the first write preserved", loaded.Plan.Goal)
	}
	if _, err := store.Save(ctx, loaded); err != nil {
		t.Fatalf("Save at current epoch: %v", err)
	}
}

// TestSQLiteStoreListsSessions: the watchdog needs the list, so the durable store must
// provide it.
func TestSQLiteStoreListsSessions(t *testing.T) {
	ctx := context.Background()
	store, err := NewSQLiteStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	for _, id := range []string{"a", "b"} {
		if _, err := store.Save(ctx, SessionState{ID: id}); err != nil {
			t.Fatalf("Save %s: %v", id, err)
		}
	}
	ids, err := store.Sessions(ctx)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("sessions = %v, want two", ids)
	}
}

// TestFileStoreListsSessions: the file implementation of the same optional interface.
func TestFileStoreListsSessions(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	for _, id := range []string{"s1", "s2"} {
		if _, err := store.Save(ctx, SessionState{ID: id}); err != nil {
			t.Fatalf("Save %s: %v", id, err)
		}
	}
	ids, err := store.Sessions(ctx)
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("sessions = %v, want two", ids)
	}
}
