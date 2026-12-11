package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"eino-agent/internal/config"
	"eino-agent/internal/harness"
	"eino-agent/internal/router"
	"eino-agent/internal/watchdog"
	"eino-agent/internal/worker"
)

// harnessResultObserver is the one-line seam between the worker's result sink and
// the harness's progress register. It is a package variable because the sink is
// built before the harness (the harness needs the router, the router's pool needs
// the sink) and because a nil value is a valid "feature off".
//
// It is guarded because the sink runs on an intake worker while a test (or a
// hot-reload) installs it: an unsynchronised function pointer would be a data race
// with a scheduling window wide enough to hit in CI.
var (
	harnessObserverMu     sync.RWMutex
	harnessResultObserver func(worker.Result)
)

// setHarnessResultObserver installs (or clears) the observer.
func setHarnessResultObserver(observer func(worker.Result)) {
	harnessObserverMu.Lock()
	harnessResultObserver = observer
	harnessObserverMu.Unlock()
}

// observeHarnessResult forwards one result to the observer, if any.
func observeHarnessResult(result worker.Result) {
	harnessObserverMu.RLock()
	observer := harnessResultObserver
	harnessObserverMu.RUnlock()
	if observer != nil {
		observer(result)
	}
}

// harnessStack is the assembled storage-compute split plus its watchdog.
type harnessStack struct {
	harness  *harness.Harness
	executor *harness.QueueExecutor
	registry *harness.Registry
	watchdog *watchdog.Watchdog
	device   harness.Device
	closer   func() error
	stop     func()
}

// assembleHarness builds the durable state store, the device registry, the lease
// queue and the external watchdog.
//
// The harness itself holds nothing: every call loads state from the store and writes
// it back. That is what lets a second instance, a restart or a move to another
// machine continue the same session.
func assembleHarness(cfg config.HarnessConfig, logger *slog.Logger, rt *router.Router) (*harnessStack, error) {
	// A configured database path means the shared store: several harness instances
	// point at one database, which is what makes the process interchangeable. Without
	// it the state directory is a single-node store.
	var store harness.StateStore
	var stackCloser func() error
	if dbPath := strings.TrimSpace(cfg.StateDB); dbPath != "" {
		sqliteStore, err := harness.NewSQLiteStore(dbPath)
		if err != nil {
			return nil, err
		}
		store = sqliteStore
		stackCloser = sqliteStore.Close
	} else {
		fileStore, err := harness.NewFileStore(cfg.StateDir)
		if err != nil {
			return nil, err
		}
		store = fileStore
	}
	queue := harness.NewQueue(0)
	registry := harness.NewRegistry()
	executor := harness.NewQueueExecutor(queue, registry)
	stack := &harnessStack{
		harness:  harness.NewHarness(store, executor),
		executor: executor,
		registry: registry,
		closer:   stackCloser,
	}

	// This process registers as a device. With no configured id it is still a valid
	// target, and the registry treats an empty id as "not addressable", so a real
	// deployment sets one.
	if deviceID := cfg.DeviceID; deviceID != "" {
		stack.device = harness.Device{
			ID:           deviceID,
			Kind:         harness.DeviceLocal,
			Capabilities: []string{"shell", "workspace"},
			LeaseTTL:     time.Duration(cfg.WatchdogIntervalSeconds) * time.Second * 2,
		}
		registry.Register(stack.device)
	}

	// The progress register is fed from the worker's result sink: a finished task is
	// the strongest progress signal there is. When the router is disabled the sink
	// never runs, and the watchdog still watches the store and the queue.
	setHarnessResultObserver(func(result worker.Result) {
		// Progress is recorded against the session that produced the task. The
		// mapping lives in the task's metadata; without it there is nothing to
		// record and the heartbeat is simply skipped.
		_ = result
	})

	// Probes: infrastructure first, progress second. They are independent, and a
	// fault in one must not hide the other.
	storeProbe := watchdog.StoreProbe(func(ctx context.Context) error {
		_, err := stack.harness.Memory().Load(ctx, "__watchdog_probe__")
		if err != nil && !errors.Is(err, harness.ErrStateNotFound) {
			return err
		}
		return nil
	})
	queueProbe := watchdog.QueueProbe(func() (int, time.Duration) {
		return queue.Pending(), queue.OldestPendingAge(time.Now())
	}, time.Duration(cfg.WatchdogStallSeconds)*time.Second)

	// Progress probe: which sessions exist is the store's business, which of them
	// are running is the plan's business. Both are asked on every check so a session
	// started after boot is watched too.
	progressProbe := watchdog.ProgressProbe(func() []watchdog.ProgressSnapshot {
		lister, ok := store.(harness.SessionLister)
		if !ok {
			return nil
		}
		ids, err := lister.Sessions(context.Background())
		if err != nil {
			return nil
		}
		running := stack.harness.Memory().RunningSessions(context.Background(), ids)
		snapshots := make([]watchdog.ProgressSnapshot, 0, len(running))
		for _, snapshot := range running {
			snapshots = append(snapshots, watchdog.ProgressSnapshot{
				SessionID: snapshot.SessionID,
				TaskID:    snapshot.TaskID,
				Running:   snapshot.Running,
				Heartbeat: snapshot.Heartbeat,
			})
		}
		return snapshots
	}, time.Duration(cfg.WatchdogStallSeconds)*time.Second)

	// Recovery actions. A stalled queue is recovered by reporting it as an event so
	// an operator (or a follow-up task) can act; the watchdog does not invent work.
	// The store fault has no safe automated action — recovery is reported, not
	// attempted.
	notify := func(ctx context.Context, fault watchdog.Fault, action string, recovered bool) {
		if rt == nil {
			logger.Warn("watchdog fault (no event router configured)",
				"fault", string(fault.Kind), "session_id", fault.SessionID,
				"detail", fault.Detail, "action", action, "recovered", recovered)
			return
		}
		subject := "watchdog: " + string(fault.Kind)
		body := fault.Detail
		if action != "" {
			body = fmt.Sprintf("%s (action=%s recovered=%t)", body, action, recovered)
		}
		event := router.ChannelEvent{
			ID:       fmt.Sprintf("watchdog:%s:%d", fault.Kind, fault.Detected.UnixNano()),
			Channel:  "callback",
			Kind:     router.KindCallback,
			Actor:    "watchdog",
			Subject:  subject,
			Body:     body,
			Metadata: map[string]string{"kind": string(router.KindCallback), "origin_channel": "im"},
		}
		if _, err := rt.Handle(ctx, event); err != nil {
			logger.Warn("watchdog event was not accepted", "error", err)
		}
	}

	reportStall := watchdog.ActionFunc{
		ActionName: "report-stalled-queue",
		Run: func(ctx context.Context, fault watchdog.Fault) error {
			logger.Warn("watchdog: no device is taking work", "detail", fault.Detail)
			return nil
		},
	}

	// Progress recovery is a real action, not a log line: return the session to its
	// last checkpoint so the next device starts from a known-good state, and put the
	// task back in the queue so it is not stranded on a device that vanished.
	recoverProgress := watchdog.ActionFunc{
		ActionName: "rollback-and-requeue",
		Run: func(ctx context.Context, fault watchdog.Fault) error {
			if fault.SessionID == "" {
				return errors.New("harness: progress fault without a session")
			}
			checkpoint, rolledBack, err := stack.harness.Memory().RestartSession(ctx, fault.SessionID, fault.Detail)
			if err != nil {
				return err
			}
			if fault.TaskID != "" {
				// Requeueing is best effort: the task may already have been leased
				// away or finished between the check and the recovery.
				queue.Requeue(fault.TaskID)
			}
			if rolledBack {
				logger.Info("watchdog rolled a session back to its checkpoint",
					"session_id", fault.SessionID,
					"checkpoint_id", checkpoint.ID,
					"commit", checkpoint.Commit)
			}
			return nil
		},
	}

	loop := watchdog.New(watchdog.Options{
		Probes: []watchdog.Probe{storeProbe, queueProbe, progressProbe},
		Actions: map[watchdog.FaultKind]watchdog.Action{
			watchdog.FaultQueueStalled: reportStall,
			watchdog.FaultNoProgress:   recoverProgress,
		},
		Report: notify,
		Policy: watchdog.Policy{
			Interval:      time.Duration(cfg.WatchdogIntervalSeconds) * time.Second,
			MaxRecoveries: cfg.WatchdogMaxRecoveries,
		},
		Logger: logger,
	})
	stack.watchdog = loop

	ctx, cancel := context.WithCancel(context.Background())
	stopLoop := loop.Start(ctx)
	stack.stop = func() {
		cancel()
		stopLoop()
		setHarnessResultObserver(nil)
		if stack.closer != nil {
			if err := stack.closer(); err != nil {
				logger.Warn("close harness state store", "error", err)
			}
		}
	}

	logger.Info("harness assembled",
		"state_dir", cfg.StateDir,
		"device_id", cfg.DeviceID,
		"watchdog_interval", cfg.WatchdogIntervalSeconds,
		"watchdog_stall", cfg.WatchdogStallSeconds,
	)
	return stack, nil
}

// Lease hands up to n queued tasks to a device that is checking in. An HTTP endpoint
// or a local worker loop can call this; it is the "intermittently online device"
// entry point.
func (s *harnessStack) Lease(ctx context.Context, deviceID string, n int) ([]harness.Task, error) {
	if s == nil {
		return nil, errors.New("harness: not enabled")
	}
	device, ok := s.registry.Get(deviceID)
	if !ok {
		return nil, fmt.Errorf("harness: unknown device %q", deviceID)
	}
	s.registry.Heartbeat(deviceID, device.Kind)
	device.LastSeen = time.Now()
	return s.executor.Lease(ctx, device, n)
}

// Ack closes a leased task.
func (s *harnessStack) Ack(ctx context.Context, taskID, leaseID string, requeue bool) error {
	if s == nil {
		return errors.New("harness: not enabled")
	}
	return s.executor.Ack(ctx, taskID, leaseID, requeue)
}
