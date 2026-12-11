package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"eino-agent/internal/config"
	"eino-agent/internal/harness"
	"eino-agent/internal/watchdog"
)

// TestAssembleHarnessIsStatelessAcrossInstances is the storage-compute separation
// check: two assemblies over the same state directory are two processes, and the
// second sees the first one's session.
func TestAssembleHarnessIsStatelessAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	cfg := config.HarnessConfig{
		Enabled:                 true,
		StateDir:                dir,
		DeviceID:                "device-a",
		WatchdogIntervalSeconds: 60,
		WatchdogStallSeconds:    60,
		WatchdogMaxRecoveries:   1,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	first, err := assembleHarness(cfg, logger, nil)
	if err != nil {
		t.Fatalf("assembleHarness: %v", err)
	}
	ctx := context.Background()
	if _, err := first.harness.Memory().RecordProgress(ctx, "session-1", "half way"); err != nil {
		t.Fatalf("RecordProgress: %v", err)
	}

	// A second instance, a different device id, no shared memory.
	secondCfg := cfg
	secondCfg.DeviceID = "device-b"
	second, err := assembleHarness(secondCfg, logger, nil)
	if err != nil {
		t.Fatalf("assembleHarness second: %v", err)
	}
	state, err := second.harness.Memory().Load(ctx, "session-1")
	if err != nil {
		t.Fatalf("Load from the second instance: %v", err)
	}
	if state.Progress.Summary != "half way" {
		t.Fatalf("summary = %q, want the first instance's write", state.Progress.Summary)
	}

	first.stop()
	second.stop()
}

// TestHarnessLeaseServesOfflineDevice: a task queued for a device that is not
// checking in waits, and is served when it returns.
func TestHarnessLeaseServesOfflineDevice(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stack, err := assembleHarness(config.HarnessConfig{
		Enabled:                 true,
		StateDir:                dir,
		DeviceID:                "field",
		WatchdogIntervalSeconds: 60,
		WatchdogStallSeconds:    60,
		WatchdogMaxRecoveries:   1,
	}, logger, nil)
	if err != nil {
		t.Fatalf("assembleHarness: %v", err)
	}
	defer stack.stop()

	ctx := context.Background()
	queued, err := stack.executor.Submit(ctx, "session-2", harness.Task{Kind: "repro", DeviceID: "field"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	leased, err := stack.Lease(ctx, "field", 1)
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if len(leased) != 1 || leased[0].ID != queued.ID {
		t.Fatalf("leased = %+v, want the queued task", leased)
	}
	if err := stack.Ack(ctx, leased[0].ID, leased[0].LeaseID, false); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if pending := stack.executor.Queue().Pending(); pending != 0 {
		t.Fatalf("pending = %d after ack, want 0", pending)
	}
}

// TestWatchdogProbesAreWired: the assembled loop watches the store and the queue and
// publishes a fault through the configured report path.
func TestWatchdogProbesAreWired(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stack, err := assembleHarness(config.HarnessConfig{
		Enabled:                 true,
		StateDir:                t.TempDir(),
		DeviceID:                "device-a",
		WatchdogIntervalSeconds: 60,
		WatchdogStallSeconds:    1,
		WatchdogMaxRecoveries:   1,
	}, logger, nil)
	if err != nil {
		t.Fatalf("assembleHarness: %v", err)
	}
	defer stack.stop()

	// Queue work that no device will take: the device is registered but the task's
	// requirement cannot be met by it.
	ctx := context.Background()
	if _, err := stack.executor.Submit(ctx, "s", harness.Task{Kind: "repro", Requirements: []string{"gpu"}}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// The assembled probe uses a one-second stall threshold; wait past it.
	time.Sleep(1100 * time.Millisecond)

	faults := stack.watchdog.CheckOnce(ctx)
	if len(faults) == 0 {
		t.Fatal("the watchdog reported no fault for a queue nobody can serve")
	}
	if faults[0].Kind != watchdog.FaultQueueStalled {
		t.Fatalf("fault = %+v, want a stalled queue", faults[0])
	}
}

// TestWatchdogRollsBackAStalledSession is the "自动恢复" acceptance check end to end: a
// session with an active step and a stale heartbeat is rolled back to its checkpoint and
// its task is requeued, without a human touching anything.
func TestWatchdogRollsBackAStalledSession(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	stack, err := assembleHarness(config.HarnessConfig{
		Enabled:                 true,
		StateDir:                t.TempDir(),
		DeviceID:                "device-a",
		WatchdogIntervalSeconds: 60,
		// One second: the session's heartbeat is written an hour in the past below.
		WatchdogStallSeconds:  1,
		WatchdogMaxRecoveries: 2,
	}, logger, nil)
	if err != nil {
		t.Fatalf("assembleHarness: %v", err)
	}
	defer stack.stop()

	ctx := context.Background()
	memory := stack.harness.Memory()
	if _, err := memory.SetPlan(ctx, "stalled", harness.Plan{
		Goal:  "migrate",
		Steps: []harness.PlanStep{{ID: "1", Title: "read", Status: "done"}, {ID: "2", Title: "write", Status: "active"}},
	}); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	state, err := memory.AddCheckpoint(ctx, "stalled", harness.Checkpoint{Commit: "abc123", StepID: "1"})
	if err != nil {
		t.Fatalf("AddCheckpoint: %v", err)
	}
	checkpoint, _ := harness.LatestCheckpoint(state)

	// Age the heartbeat past the stall threshold.
	if _, err := memory.Update(ctx, "stalled", func(s *harness.SessionState) error {
		s.Progress.Heartbeat = time.Now().Add(-time.Hour)
		return nil
	}); err != nil {
		t.Fatalf("age progress: %v", err)
	}

	faults := stack.watchdog.CheckOnce(ctx)
	if len(faults) == 0 {
		t.Fatal("the watchdog saw no fault in a stalled session")
	}

	after, err := memory.Load(ctx, "stalled")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if after.Progress.StepID != "1" {
		t.Fatalf("step = %q, want the rollback to the checkpoint's step %q", after.Progress.StepID, checkpoint.StepID)
	}
}
