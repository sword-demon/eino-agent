package watchdog

import (
	"context"
	"errors"
	"testing"
	"time"
)

// countingAction records how often it ran and can be made to fail.
type countingAction struct {
	calls int
	fail  bool
}

func (a *countingAction) Name() string { return "test-recovery" }

func (a *countingAction) Apply(context.Context, Fault) error {
	a.calls++
	if a.fail {
		return errors.New("recovery failed")
	}
	return nil
}

// report collects what the watchdog published.
type report struct {
	faults    []Fault
	actions   []string
	recovered []bool
}

func (r *report) observe(_ context.Context, fault Fault, action string, recovered bool) {
	r.faults = append(r.faults, fault)
	r.actions = append(r.actions, action)
	r.recovered = append(r.recovered, recovered)
}

// TestWatchdogRecoversStalledSession: the loop detects a session with no heartbeat
// and applies the configured action once per check.
func TestWatchdogRecoversStalledSession(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	action := &countingAction{}
	observed := &report{}

	stalled := func() []ProgressSnapshot {
		return []ProgressSnapshot{{
			SessionID: "s1",
			TaskID:    "t1",
			Running:   true,
			Heartbeat: now.Add(-30 * time.Minute),
		}}
	}
	watchdog := New(Options{
		Probes:  []Probe{ProgressProbe(stalled, 10*time.Minute)},
		Actions: map[FaultKind]Action{FaultNoProgress: action},
		Report:  observed.observe,
		Now:     func() time.Time { return now },
	})

	faults := watchdog.CheckOnce(context.Background())
	if len(faults) != 1 {
		t.Fatalf("faults = %d, want 1", len(faults))
	}
	if faults[0].Kind != FaultNoProgress || faults[0].SessionID != "s1" {
		t.Fatalf("fault = %+v", faults[0])
	}
	if action.calls != 1 {
		t.Fatalf("action calls = %d, want 1", action.calls)
	}
	if len(observed.recovered) != 1 || !observed.recovered[0] {
		t.Fatalf("report = %+v, want a recovered fault", observed)
	}
	if got := watchdog.Stats().Faults; got != 1 {
		t.Fatalf("Faults = %d, want 1", got)
	}
}

// TestWatchdogStopsAfterRecoveryBudget: a session that keeps breaking is escalated
// instead of being rescued forever — an infinite rescue loop is an outage with extra
// steps.
func TestWatchdogStopsAfterRecoveryBudget(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	action := &countingAction{}
	observed := &report{}
	stalled := func() []ProgressSnapshot {
		return []ProgressSnapshot{{SessionID: "s1", Running: true, Heartbeat: now.Add(-time.Hour)}}
	}
	watchdog := New(Options{
		Probes:  []Probe{ProgressProbe(stalled, time.Minute)},
		Actions: map[FaultKind]Action{FaultNoProgress: action},
		Report:  observed.observe,
		Policy:  Policy{MaxRecoveries: 2},
		Now:     func() time.Time { return now },
	})

	for i := 0; i < 4; i++ {
		watchdog.CheckOnce(context.Background())
	}
	if action.calls != 2 {
		t.Fatalf("action calls = %d, want the budget of 2", action.calls)
	}
	// The last report must be the escalation, not another recovery.
	last := len(observed.actions) - 1
	if observed.actions[last] != "escalate" || observed.recovered[last] {
		t.Fatalf("last report = %q recovered=%v, want an escalation", observed.actions[last], observed.recovered[last])
	}
}

// TestWatchdogReportsFailedRecovery: a recovery that fails must be reported as not
// recovered so an operator sees it.
func TestWatchdogReportsFailedRecovery(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	action := &countingAction{fail: true}
	observed := &report{}
	watchdog := New(Options{
		Probes: []Probe{ProbeFunc{ProbeName: "always", Run: func(context.Context) *Fault {
			return &Fault{Kind: FaultNoProgress, SessionID: "s1"}
		}}},
		Actions: map[FaultKind]Action{FaultNoProgress: action},
		Report:  observed.observe,
		Now:     func() time.Time { return now },
	})
	watchdog.CheckOnce(context.Background())
	if len(observed.recovered) != 1 || observed.recovered[0] {
		t.Fatalf("report = %+v, want a failed recovery", observed)
	}
}

// TestWatchdogSurvivesPanickingProbe: the watchdog is the component that must outlive
// everything it watches, so a broken probe is isolated.
func TestWatchdogSurvivesPanickingProbe(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	watchdog := New(Options{
		Probes: []Probe{
			ProbeFunc{ProbeName: "boom", Run: func(context.Context) *Fault { panic("probe exploded") }},
			ProbeFunc{ProbeName: "healthy", Run: func(context.Context) *Fault { return nil }},
		},
		Now: func() time.Time { return now },
	})
	// No panic escapes, and no fault is invented from the panicking probe.
	if faults := watchdog.CheckOnce(context.Background()); len(faults) != 0 {
		t.Fatalf("faults = %+v, want none", faults)
	}
}

// TestWatchdogReportsUnconfiguredFault: an observed fault with no action is still
// reported; the watchdog does not invent a recovery it was not given.
func TestWatchdogReportsUnconfiguredFault(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	observed := &report{}
	watchdog := New(Options{
		Probes: []Probe{ProbeFunc{ProbeName: "queue", Run: func(context.Context) *Fault {
			return &Fault{Kind: FaultQueueStalled, Detail: "nobody is taking work"}
		}}},
		Report: observed.observe,
		Now:    func() time.Time { return now },
	})
	watchdog.CheckOnce(context.Background())
	if len(observed.actions) != 1 || observed.actions[0] != "" || observed.recovered[0] {
		t.Fatalf("report = %+v, want an unactioned observation", observed)
	}
}

// errStopTicks ends the loop in tests.
var errStopTicks = errors.New("stop ticking")

// TestWatchdogRunLoopTicksAndStops: the loop runs on its own clock and returns when
// cancelled.
func TestWatchdogRunLoopTicksAndStops(t *testing.T) {
	ticks := 0
	watchdog := New(Options{
		Probes: []Probe{ProbeFunc{ProbeName: "noop", Run: func(context.Context) *Fault { return nil }}},
		Policy: Policy{Interval: time.Millisecond},
		Tick: func(ctx context.Context, _ time.Duration) error {
			ticks++
			if ticks >= 3 {
				// A real ticker only returns on cancellation; the test stops the
				// loop with a sentinel so the assertion is not timing dependent.
				return errStopTicks
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchdog.Run(ctx)
	if ticks < 3 {
		t.Fatalf("ticks = %d, want the loop to have run", ticks)
	}
}

// TestStoreProbeReportsUnreachable: a harness that cannot read its own memory is
// stopped, not degraded.
func TestStoreProbeReportsUnreachable(t *testing.T) {
	down := true
	probe := StoreProbe(func(context.Context) error {
		if down {
			return errors.New("dial tcp: refused")
		}
		return nil
	})
	fault := probe.Check(context.Background())
	if fault == nil || fault.Kind != FaultStoreUnreachable || fault.Severity != 1 {
		t.Fatalf("fault = %+v, want a store fault at full severity", fault)
	}
	down = false
	if probe.Check(context.Background()) != nil {
		t.Fatal("healthy store reported a fault")
	}
}

// TestQueueProbeUsesAgeNotSize: a large queue that is draining is healthy; a small
// queue nobody touches is not.
func TestQueueProbeUsesAgeNotSize(t *testing.T) {
	busy := QueueProbe(func() (int, time.Duration) { return 100, time.Second }, time.Minute)
	if fault := busy.Check(context.Background()); fault != nil {
		t.Fatalf("a draining queue was reported as stalled: %+v", fault)
	}
	stuck := QueueProbe(func() (int, time.Duration) { return 1, time.Hour }, time.Minute)
	if fault := stuck.Check(context.Background()); fault == nil || fault.Kind != FaultQueueStalled {
		t.Fatalf("a stuck queue was not reported: %+v", fault)
	}
}
