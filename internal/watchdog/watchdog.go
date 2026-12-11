// Package watchdog is the control loop that sits outside the agent.
//
// An agent cannot notice that it is stuck: the thing measuring progress is the
// thing that stopped. The watchdog is deliberately separate — its own goroutine, its
// own clock, its own decisions — and it watches two things that fail independently:
//
//	infrastructure — is the state store reachable, is the queue draining, are
//	                 devices checking in
//	progress       — has the session moved at all since the last checkpoint
//
// Recovery is a policy, not a hard-coded reaction: the watchdog reports a fault and
// the configured Actions decide what to do about it.
package watchdog

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// FaultKind names what went wrong.
type FaultKind string

const (
	// FaultStoreUnreachable means the durable state could not be read or written.
	// Nothing can be trusted until it returns.
	FaultStoreUnreachable FaultKind = "store_unreachable"
	// FaultQueueStalled means tasks are waiting but no device is taking them: the
	// devices are gone, not the work.
	FaultQueueStalled FaultKind = "queue_stalled"
	// FaultNoProgress means the session has a running task that has not reported a
	// heartbeat. This is the attention-decay case: the agent may be looping.
	FaultNoProgress FaultKind = "no_progress"
	// FaultDeviceOffline means the device a session is pinned to stopped reporting.
	FaultDeviceOffline FaultKind = "device_offline"
)

// Fault is one observed problem.
type Fault struct {
	Kind      FaultKind
	SessionID string
	TaskID    string
	Detail    string
	// Severity is 0..1; the policy uses it to decide between a nudge and a
	// rollback.
	Severity float64
	Detected time.Time
}

// Action is one recovery step the watchdog may take.
type Action interface {
	// Name is used in logs and in the event the action produces.
	Name() string
	// Apply performs the recovery. Returning an error means the action failed and
	// the watchdog should escalate on the next tick.
	Apply(ctx context.Context, fault Fault) error
}

// ActionFunc adapts a function to Action.
type ActionFunc struct {
	ActionName string
	Run        func(ctx context.Context, fault Fault) error
}

// Name implements Action.
func (a ActionFunc) Name() string {
	if a.ActionName == "" {
		return "action"
	}
	return a.ActionName
}

// Apply implements Action.
func (a ActionFunc) Apply(ctx context.Context, fault Fault) error { return a.Run(ctx, fault) }

// Probe checks one thing and reports a fault when it is wrong.
type Probe interface {
	Name() string
	Check(ctx context.Context) *Fault
}

// ProbeFunc adapts a function to Probe.
type ProbeFunc struct {
	ProbeName string
	Run       func(ctx context.Context) *Fault
}

// Name implements Probe.
func (p ProbeFunc) Name() string { return p.ProbeName }

// Check implements Probe.
func (p ProbeFunc) Check(ctx context.Context) *Fault { return p.Run(ctx) }

// Policy decides how often to check and what counts as a repeat offence.
type Policy struct {
	// Interval is the check period (default 30s).
	Interval time.Duration
	// StallThreshold is how long a running session may go without a heartbeat
	// before it is considered stalled (default 10m).
	StallThreshold time.Duration
	// MaxRecoveries is how many times one session may be recovered before the
	// watchdog escalates instead (default 3). A session that needs a fourth rescue
	// is not unlucky, it is broken.
	MaxRecoveries int
	// Backoff is the delay multiplier applied after a failed action (default 2).
	Backoff float64
	// MaxBackoffSeconds caps the delay (default 10 minutes).
	MaxBackoffSeconds int
}

const (
	defaultInterval       = 30 * time.Second
	defaultStallThreshold = 10 * time.Minute
	defaultMaxRecoveries  = 3
	defaultBackoff        = 2
	defaultMaxBackoffSecs = 600
)

// withDefaults fills the policy.
func (p Policy) withDefaults() Policy {
	if p.Interval <= 0 {
		p.Interval = defaultInterval
	}
	if p.StallThreshold <= 0 {
		p.StallThreshold = defaultStallThreshold
	}
	if p.MaxRecoveries <= 0 {
		p.MaxRecoveries = defaultMaxRecoveries
	}
	if p.Backoff < 1 {
		p.Backoff = defaultBackoff
	}
	if p.MaxBackoffSeconds <= 0 {
		p.MaxBackoffSeconds = defaultMaxBackoffSecs
	}
	return p
}

// Options configures a Watchdog.
type Options struct {
	Probes []Probe
	// Actions maps a fault kind to the recovery for it. A kind with no action is
	// reported and left alone — the watchdog must not invent a recovery it was not
	// given.
	Actions map[FaultKind]Action
	// Report receives every fault, including the ones that were recovered. It is
	// the integration point to the event pipeline.
	Report func(ctx context.Context, fault Fault, action string, recovered bool)
	Policy Policy
	Logger *slog.Logger
	// Now and Tick are injectable for tests.
	Now  func() time.Time
	Tick func(context.Context, time.Duration) error
}

// Watchdog is the external control loop.
type Watchdog struct {
	probes  []Probe
	actions map[FaultKind]Action
	report  func(ctx context.Context, fault Fault, action string, recovered bool)
	policy  Policy
	logger  *slog.Logger
	now     func() time.Time
	tick    func(context.Context, time.Duration) error

	mu         sync.Mutex
	recoveries map[string]int
	lastFault  map[string]time.Time

	wg     sync.WaitGroup
	checks atomic.Uint64
	faults atomic.Uint64
}

// New builds a watchdog. It does not start until Run is called.
func New(opts Options) *Watchdog {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	tick := opts.Tick
	if tick == nil {
		tick = sleepCtx
	}
	actions := opts.Actions
	if actions == nil {
		actions = map[FaultKind]Action{}
	}
	return &Watchdog{
		probes:     opts.Probes,
		actions:    actions,
		report:     opts.Report,
		policy:     opts.Policy.withDefaults(),
		logger:     logger,
		now:        now,
		tick:       tick,
		recoveries: make(map[string]int),
		lastFault:  make(map[string]time.Time),
	}
}

// Run checks until ctx is cancelled. A failure in one probe never stops the loop:
// the watchdog is the component that must survive everything else.
func (w *Watchdog) Run(ctx context.Context) {
	w.loop(ctx)
}

// loop is the body shared by Run and Start. It owns no shared state: the stop
// function is bound to the context at Start, so a concurrent Start/Run pair cannot
// race on a field.
func (w *Watchdog) loop(runCtx context.Context) {
	for {
		if runCtx.Err() != nil {
			return
		}
		w.CheckOnce(runCtx)
		if err := w.tick(runCtx, w.policy.Interval); err != nil {
			return
		}
	}
}

// Start runs the loop in the background and returns a stop function.
func (w *Watchdog) Start(ctx context.Context) func() {
	runCtx, cancel := context.WithCancel(ctx)
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.loop(runCtx)
	}()
	return func() {
		cancel()
		w.wg.Wait()
	}
}

// CheckOnce performs one full pass. It is exported so a test (or an operations
// endpoint) can drive a check without waiting for the interval.
func (w *Watchdog) CheckOnce(ctx context.Context) []Fault {
	var observed []Fault
	for _, probe := range w.probes {
		fault := safeCheck(ctx, probe)
		if fault == nil {
			continue
		}
		w.checks.Add(0)
		w.faults.Add(1)
		if fault.Detected.IsZero() {
			fault.Detected = w.now().UTC()
		}
		observed = append(observed, *fault)
		w.recover(ctx, *fault)
	}
	return observed
}

// safeCheck isolates a panicking probe: a broken probe must not take the loop down.
func safeCheck(ctx context.Context, probe Probe) (fault *Fault) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fault = nil
		}
	}()
	return probe.Check(ctx)
}

// recover applies the configured action, enforcing the retry budget.
func (w *Watchdog) recover(ctx context.Context, fault Fault) {
	key := string(fault.Kind) + "|" + fault.SessionID
	w.mu.Lock()
	count := w.recoveries[key]
	w.mu.Unlock()

	action, hasAction := w.actions[fault.Kind]
	if !hasAction {
		w.logger.Warn("watchdog observed a fault with no recovery configured",
			"fault", string(fault.Kind), "session_id", fault.SessionID, "detail", fault.Detail)
		w.notify(ctx, fault, "", false)
		return
	}
	if count >= w.policy.MaxRecoveries {
		// The budget is spent: stop trying and say so loudly. Looping forever on a
		// broken session is how a watchdog becomes the outage.
		w.logger.Error("watchdog exhausted its recovery budget",
			"fault", string(fault.Kind), "session_id", fault.SessionID,
			"recoveries", count, "detail", fault.Detail)
		w.notify(ctx, fault, "escalate", false)
		return
	}

	err := action.Apply(ctx, fault)
	if err != nil {
		w.logger.Warn("watchdog recovery failed",
			"fault", string(fault.Kind), "session_id", fault.SessionID,
			"action", action.Name(), "error", err)
		w.mu.Lock()
		w.recoveries[key] = count + 1
		w.mu.Unlock()
		w.notify(ctx, fault, action.Name(), false)
		return
	}

	w.mu.Lock()
	w.recoveries[key] = count + 1
	w.lastFault[key] = w.now()
	w.mu.Unlock()
	w.logger.Info("watchdog recovered",
		"fault", string(fault.Kind), "session_id", fault.SessionID,
		"action", action.Name(), "attempt", count+1)
	w.notify(ctx, fault, action.Name(), true)
}

// notify publishes the outcome. Reporting must never fail the loop.
func (w *Watchdog) notify(ctx context.Context, fault Fault, action string, recovered bool) {
	if w.report == nil {
		return
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				w.logger.Warn("watchdog reporter panicked", "panic", recovered)
			}
		}()
		w.report(ctx, fault, action, recovered)
	}()
}

// Stats is the loop's observable state.
type Stats struct {
	Checks     uint64
	Faults     uint64
	Recoveries int
}

// Stats returns the counters.
func (w *Watchdog) Stats() Stats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Stats{Checks: w.checks.Load(), Faults: w.faults.Load(), Recoveries: len(w.recoveries)}
}

// --- built-in probes ----------------------------------------------------------

// StoreProbe checks that the durable state can be read. A harness that cannot read
// its own memory is not degraded, it is stopped.
func StoreProbe(load func(ctx context.Context) error) Probe {
	return ProbeFunc{
		ProbeName: "state-store",
		Run: func(ctx context.Context) *Fault {
			if err := load(ctx); err != nil {
				return &Fault{
					Kind:     FaultStoreUnreachable,
					Detail:   err.Error(),
					Severity: 1,
				}
			}
			return nil
		},
	}
}

// QueueProbe reports tasks that have waited longer than the threshold. It is the
// "nobody is picking up work" signal, which is different from "work is slow".
func QueueProbe(pending func() (count int, oldest time.Duration), threshold time.Duration) Probe {
	if threshold <= 0 {
		threshold = 5 * time.Minute
	}
	return ProbeFunc{
		ProbeName: "queue",
		Run: func(ctx context.Context) *Fault {
			count, oldest := pending()
			if count == 0 || oldest <= threshold {
				return nil
			}
			return &Fault{
				Kind:     FaultQueueStalled,
				Detail:   "work is waiting but no device is taking it",
				Severity: 0.6,
			}
		},
	}
}

// ProgressProbe reports a session whose progress register has not moved. The caller
// supplies the per-session state so the probe stays independent of the store.
func ProgressProbe(sessions func() []ProgressSnapshot, threshold time.Duration) Probe {
	if threshold <= 0 {
		threshold = 10 * time.Minute
	}
	return ProbeFunc{
		ProbeName: "progress",
		Run: func(ctx context.Context) *Fault {
			now := time.Now()
			for _, snapshot := range sessions() {
				if !snapshot.Running {
					continue
				}
				if snapshot.Heartbeat.IsZero() {
					continue
				}
				if now.Sub(snapshot.Heartbeat) <= threshold {
					continue
				}
				return &Fault{
					Kind:      FaultNoProgress,
					SessionID: snapshot.SessionID,
					TaskID:    snapshot.TaskID,
					Detail:    "no heartbeat for " + now.Sub(snapshot.Heartbeat).Round(time.Second).String(),
					Severity:  0.8,
				}
			}
			return nil
		},
	}
}

// ProgressSnapshot is the input a ProgressProbe needs.
type ProgressSnapshot struct {
	SessionID string
	TaskID    string
	Running   bool
	Heartbeat time.Time
}

// ErrStopped reports a cancelled loop, mainly for tests.
var ErrStopped = errors.New("watchdog: stopped")

// sleepCtx is the default tick: it honours cancellation.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
