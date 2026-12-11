// Package guard holds the hard constraints around an autonomous agent: the control
// catalog, the permission fence, the hard budget cap and the sandbox profile.
//
// Everything here is a boundary, not a heuristic. A boundary that degrades under load
// is not a boundary — hence no fallbacks: a missing grant denies, an exhausted budget
// aborts, and a task may not choose its own sandbox.
package guard

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Layer names where a control acts.
type Layer string

const (
	LayerRouter  Layer = "router"
	LayerWorker  Layer = "worker"
	LayerHarness Layer = "harness"
	LayerSandbox Layer = "sandbox"
)

// Control is one protective measure with the two pieces of metadata the design
// requires of every control:
//
//   - Guards: the failure scenario it exists to prevent.
//   - RemovableWhen: the condition under which it is ineffective or can be removed.
//
// Both are mandatory. A control nobody can justify is a control nobody can safely
// delete, and a control without a removal condition becomes permanent by accident.
type Control struct {
	ID      string
	Layer   Layer
	Summary string
	// Guards is the concrete failure this prevents ("a provider resend runs the same
	// repro twice and doubles the model bill").
	Guards string
	// RemovableWhen is the observable condition that makes the control unnecessary or
	// ineffective ("when no channel can deliver duplicates: every provider sets a
	// delivery id").
	RemovableWhen string
}

// Validate enforces the metadata requirement.
func (c Control) Validate() error {
	var problems []string
	if strings.TrimSpace(c.ID) == "" {
		problems = append(problems, "id is required")
	}
	if strings.TrimSpace(c.Summary) == "" {
		problems = append(problems, "summary is required")
	}
	if strings.TrimSpace(c.Guards) == "" {
		problems = append(problems, "guards (failure scenario) is required")
	}
	if strings.TrimSpace(c.RemovableWhen) == "" {
		problems = append(problems, "removable_when is required")
	}
	switch c.Layer {
	case LayerRouter, LayerWorker, LayerHarness, LayerSandbox:
	default:
		problems = append(problems, fmt.Sprintf("unknown layer %q", c.Layer))
	}
	if len(problems) > 0 {
		return fmt.Errorf("guard: control %q: %s", c.ID, strings.Join(problems, "; "))
	}
	return nil
}

// Catalog is the registry of every control the deployment believes it has.
//
// It is a list, not a policy: it exists so that controls can be audited (which one
// fired, which one never fires) and so that removing one is a deliberate act backed by
// its RemovableWhen condition.
type Catalog struct {
	mu       sync.RWMutex
	controls map[string]Control
	order    []string
	fired    map[string]int64
	blocked  map[string]int64
}

// NewCatalog builds an empty catalog.
func NewCatalog() *Catalog {
	return &Catalog{
		controls: make(map[string]Control),
		fired:    make(map[string]int64),
		blocked:  make(map[string]int64),
	}
}

// Register adds a control, rejecting one without the required metadata.
func (c *Catalog) Register(control Control) error {
	if err := control.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.controls[control.ID]; exists {
		return fmt.Errorf("guard: control %q is already registered", control.ID)
	}
	c.controls[control.ID] = control
	c.order = append(c.order, control.ID)
	return nil
}

// MustRegister is Register for package-level wiring where a duplicate or an
// incomplete control is a programming error, not a runtime condition.
func (c *Catalog) MustRegister(control Control) {
	if err := c.Register(control); err != nil {
		panic(err)
	}
}

// Observe records that a control acted. "blocked" distinguishes a measure that caught
// something from one that merely ran: a gate that never blocks is not protecting
// anything, and that is exactly what the report needs to show.
func (c *Catalog) Observe(controlID string, blocked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, known := c.controls[controlID]; !known {
		return
	}
	c.fired[controlID]++
	if blocked {
		c.blocked[controlID]++
	}
}

// ControlReport is one control's observed behaviour.
type ControlReport struct {
	Control Control
	Fired   int64
	Blocked int64
	// BlockRate is blocked/fired; 0 when the control never fired.
	BlockRate float64
	// NeverFired marks a control that has not acted at all: the first candidate for
	// review, since an unexercised control may already be dead code.
	NeverFired bool
}

// Report returns every control with its counters, ordered by id.
func (c *Catalog) Report() []ControlReport {
	c.mu.RLock()
	defer c.mu.RUnlock()

	report := make([]ControlReport, 0, len(c.order))
	for _, id := range c.order {
		control := c.controls[id]
		fired := c.fired[id]
		blocked := c.blocked[id]
		entry := ControlReport{Control: control, Fired: fired, Blocked: blocked, NeverFired: fired == 0}
		if fired > 0 {
			entry.BlockRate = float64(blocked) / float64(fired)
		}
		report = append(report, entry)
	}
	sort.Slice(report, func(a, b int) bool { return report[a].Control.ID < report[b].Control.ID })
	return report
}

// Coverage summarises the catalog: how many controls exist, how many have ever acted.
type Coverage struct {
	Total      int
	Exercised  int
	NeverFired []string
}

// Coverage computes the review surface.
func (c *Catalog) Coverage() Coverage {
	report := c.Report()
	coverage := Coverage{Total: len(report)}
	for _, entry := range report {
		if entry.NeverFired {
			coverage.NeverFired = append(coverage.NeverFired, entry.Control.ID)
			continue
		}
		coverage.Exercised++
	}
	return coverage
}

// --- permission fence ---------------------------------------------------------

// Scope is one capability a session may be granted.
type Scope string

const (
	// ScopeToolTerminal allows shell execution.
	ScopeToolTerminal Scope = "tool:terminal"
	// ScopeToolWrite allows file mutation inside the workspace.
	ScopeToolWrite Scope = "tool:write"
	// ScopeToolNetwork allows outbound requests through the egress allowlist.
	ScopeToolNetwork Scope = "tool:network"
	// ScopeDeviceExec allows the session to run work on a device.
	ScopeDeviceExec Scope = "device:exec"
	// ScopeStateWrite allows the session to checkpoint and roll back.
	ScopeStateWrite Scope = "state:write"
)

// ErrDenied reports a fence refusal. It is deliberately the same error for "no grant"
// and "wrong scope": the caller learns that it may not proceed, not what it would take
// to guess a valid grant.
var ErrDenied = errors.New("guard: permission denied")

// Grant is the least privilege one session holds on one device.
type Grant struct {
	SessionID string
	// DeviceID restricts the grant to one execution target; empty means any device the
	// session is placed on.
	DeviceID  string
	Scopes    []Scope
	ExpiresAt time.Time
	// Reason is the operator-facing justification, required so an over-broad grant is
	// visible in review.
	Reason string
}

func (g Grant) allows(scope Scope) bool {
	for _, granted := range g.Scopes {
		if granted == scope {
			return true
		}
	}
	return false
}

// Fence is the default-deny permission boundary: a session starts with nothing and can
// only do what an operator granted it, for as long as the grant lasts.
type Fence struct {
	mu     sync.RWMutex
	grants map[string]Grant
	now    func() time.Time
}

// NewFence builds an empty fence.
func NewFence() *Fence {
	return &Fence{grants: make(map[string]Grant), now: time.Now}
}

func fenceKey(sessionID, deviceID string) string {
	return strings.TrimSpace(sessionID) + "|" + strings.TrimSpace(deviceID)
}

// Allow grants scopes to a session on a device.
func (f *Fence) Allow(grant Grant) error {
	if strings.TrimSpace(grant.SessionID) == "" {
		return errors.New("guard: grant needs a session id")
	}
	if len(grant.Scopes) == 0 {
		return errors.New("guard: grant needs at least one scope")
	}
	if strings.TrimSpace(grant.Reason) == "" {
		// A grant without a reason cannot be reviewed, and an unreviewable permission
		// is how least privilege erodes.
		return errors.New("guard: grant needs a reason")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants[fenceKey(grant.SessionID, grant.DeviceID)] = grant
	return nil
}

// Revoke drops a session's grants (all devices).
func (f *Fence) Revoke(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, grant := range f.grants {
		if grant.SessionID == sessionID {
			delete(f.grants, key)
		}
	}
}

// Check reports whether a session may use a scope on a device. It tries the
// device-specific grant first, then the device-agnostic one, and denies everything else.
func (f *Fence) Check(sessionID, deviceID string, scope Scope) error {
	f.mu.RLock()
	defer f.mu.RUnlock()

	candidates := []Grant{f.grants[fenceKey(sessionID, deviceID)]}
	if deviceID != "" {
		candidates = append(candidates, f.grants[fenceKey(sessionID, "")])
	}
	now := f.now()
	for _, grant := range candidates {
		if grant.SessionID == "" {
			continue
		}
		if !grant.ExpiresAt.IsZero() && now.After(grant.ExpiresAt) {
			continue
		}
		if grant.allows(scope) {
			return nil
		}
	}
	return fmt.Errorf("%w: session %q scope %q", ErrDenied, sessionID, scope)
}

// --- hard budget cap ----------------------------------------------------------

// ErrBudgetExceeded reports that the cap is spent. Callers must abort the work: the
// contract of this limiter is that there is no degraded mode to fall back to.
var ErrBudgetExceeded = errors.New("guard: budget cap exceeded")

// Cap is the hard ceiling for one session.
type Cap struct {
	Tokens     int64
	CostMicros int64
}

// Limiter enforces a Cap. Once exhausted it stays exhausted: a later, smaller request
// does not reopen the budget, because the point of a hard cap is that the work stops.
type Limiter struct {
	cap Cap

	mu     sync.Mutex
	tokens int64
	cost   int64
	// tripped latches on the first violation so the refusal cannot be walked back by
	// refunding usage later.
	tripped bool
}

// NewLimiter builds a limiter. A zero field means "no limit on that dimension".
func NewLimiter(cap Cap) *Limiter { return &Limiter{cap: cap} }

// Charge records usage and refuses once the cap is passed.
func (l *Limiter) Charge(tokens, costMicros int64) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tripped {
		return ErrBudgetExceeded
	}
	if tokens < 0 || costMicros < 0 {
		return errors.New("guard: usage must not be negative")
	}
	l.tokens += tokens
	l.cost += costMicros
	if (l.cap.Tokens > 0 && l.tokens > l.cap.Tokens) ||
		(l.cap.CostMicros > 0 && l.cost > l.cap.CostMicros) {
		l.tripped = true
		return fmt.Errorf("%w: tokens %d/%d, cost %d/%d micros",
			ErrBudgetExceeded, l.tokens, l.cap.Tokens, l.cost, l.cap.CostMicros)
	}
	return nil
}

// Exhausted reports whether the cap has been hit.
func (l *Limiter) Exhausted() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tripped
}

// Usage returns the accumulated usage.
func (l *Limiter) Usage() (tokens, costMicros int64) {
	if l == nil {
		return 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tokens, l.cost
}

// --- sandbox profile ----------------------------------------------------------

// Isolation is how strongly the execution environment is separated.
type Isolation string

const (
	// IsolationContainer is a namespaced container: cheap, shared kernel.
	IsolationContainer Isolation = "container"
	// IsolationMicroVM is a micro-VM: stronger boundary, higher start cost.
	IsolationMicroVM Isolation = "microvm"
	// IsolationProcess is a process-level sandbox (rlimits, unshared namespaces). It is
	// the minimum this system accepts; "none" is not a valid profile.
	IsolationProcess Isolation = "process"
)

// SandboxProfile is the execution boundary, fixed by the deployment.
type SandboxProfile struct {
	Isolation Isolation
	// Network allows outbound traffic (still subject to the egress allowlist).
	Network bool
	// WriteRoots are the only paths a task may modify.
	WriteRoots []string
	// ReadOnlyBinds are host paths mounted read-only.
	ReadOnlyBinds []string
	// Source records where the profile came from, for the audit trail.
	Source string
}

// ErrTaskCannotConfigureSandbox reports a task trying to change its own boundary.
var ErrTaskCannotConfigureSandbox = errors.New("guard: sandbox profile is not task-configurable")

// Validate rejects a profile that is not isolatable.
func (p SandboxProfile) Validate() error {
	switch p.Isolation {
	case IsolationContainer, IsolationMicroVM, IsolationProcess:
	default:
		return fmt.Errorf("guard: isolation %q is not an accepted sandbox", p.Isolation)
	}
	if len(p.WriteRoots) == 0 {
		return errors.New("guard: sandbox needs at least one writable root")
	}
	return nil
}

// Resolve returns the profile a task will actually run under.
//
// A task may not supply its own profile: accepting one would let untrusted work choose
// its own boundary, which is the same as having none. The requested argument exists so
// that the refusal is explicit rather than silent.
func Resolve(pinned SandboxProfile, requested *SandboxProfile) (SandboxProfile, error) {
	if requested != nil {
		return SandboxProfile{}, fmt.Errorf("%w: task supplied a sandbox profile", ErrTaskCannotConfigureSandbox)
	}
	if err := pinned.Validate(); err != nil {
		return SandboxProfile{}, err
	}
	return pinned, nil
}

// DefaultSandboxProfile is the profile used when the deployment does not name one:
// isolated, no network, one writable root.
func DefaultSandboxProfile(writeRoot string) SandboxProfile {
	return SandboxProfile{
		Isolation:  IsolationContainer,
		Network:    false,
		WriteRoots: []string{writeRoot},
		Source:     "built-in default",
	}
}

// ErrNoSandbox reports an attempt to run with isolation disabled.
var ErrNoSandbox = errors.New("guard: execution requires a sandbox")
