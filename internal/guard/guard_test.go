package guard

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestControlRequiresBothMetadataFields: the design requires every control to name the
// failure it prevents and the condition that makes it removable. A control missing
// either cannot be registered, so the requirement cannot rot into a comment.
func TestControlRequiresBothMetadataFields(t *testing.T) {
	good := Control{
		ID:            "router.dedupe.byte",
		Layer:         LayerRouter,
		Summary:       "byte fingerprint dedupe",
		Guards:        "a provider resend runs the same repro twice",
		RemovableWhen: "every channel supplies a stable delivery id and the retry window is zero",
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid control rejected: %v", err)
	}

	noGuards := good
	noGuards.Guards = "  "
	if err := noGuards.Validate(); err == nil || !strings.Contains(err.Error(), "guards") {
		t.Fatalf("control without guards accepted: %v", err)
	}
	noRemoval := good
	noRemoval.RemovableWhen = ""
	if err := noRemoval.Validate(); err == nil || !strings.Contains(err.Error(), "removable_when") {
		t.Fatalf("control without a removal condition accepted: %v", err)
	}
}

// TestCatalogReportsNeverFiredControls: an unexercised control is the review surface —
// either it is dead code or the failure it guards against never happens.
func TestCatalogReportsNeverFiredControls(t *testing.T) {
	catalog := NewCatalog()
	active := Control{ID: "a", Layer: LayerRouter, Summary: "used", Guards: "g1", RemovableWhen: "r1"}
	idle := Control{ID: "b", Layer: LayerWorker, Summary: "unused", Guards: "g2", RemovableWhen: "r2"}
	catalog.MustRegister(active)
	catalog.MustRegister(idle)

	catalog.Observe("a", true)
	catalog.Observe("a", false)
	catalog.Observe("a", false)
	catalog.Observe("missing", true) // unknown ids are ignored, not recorded

	report := catalog.Report()
	if len(report) != 2 || report[0].Control.ID != "a" {
		t.Fatalf("report = %+v, want both controls ordered", report)
	}
	if report[0].Fired != 3 || report[0].Blocked != 1 {
		t.Fatalf("a = fired %d blocked %d, want 3/1", report[0].Fired, report[0].Blocked)
	}
	if got := report[0].BlockRate; got < 0.33 || got > 0.34 {
		t.Fatalf("block rate = %v, want 1/3", got)
	}
	if !report[1].NeverFired {
		t.Fatalf("b should be reported as never fired: %+v", report[1])
	}

	coverage := catalog.Coverage()
	if coverage.Total != 2 || coverage.Exercised != 1 || len(coverage.NeverFired) != 1 || coverage.NeverFired[0] != "b" {
		t.Fatalf("coverage = %+v", coverage)
	}
	if err := catalog.Register(active); err == nil {
		t.Fatal("duplicate control accepted")
	}
}

func TestFenceIsDefaultDeny(t *testing.T) {
	fence := NewFence()
	if err := fence.Check("s1", "device-a", ScopeToolTerminal); !errors.Is(err, ErrDenied) {
		t.Fatalf("ungranted scope = %v, want ErrDenied", err)
	}

	if err := fence.Allow(Grant{
		SessionID: "s1",
		DeviceID:  "device-a",
		Scopes:    []Scope{ScopeToolTerminal},
		Reason:    "repro needs a shell on the field laptop",
	}); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if err := fence.Check("s1", "device-a", ScopeToolTerminal); err != nil {
		t.Fatalf("granted scope refused: %v", err)
	}
	// Least privilege: another scope on the same device is still denied.
	if err := fence.Check("s1", "device-a", ScopeToolNetwork); !errors.Is(err, ErrDenied) {
		t.Fatalf("ungranted scope on a granted device = %v", err)
	}
	// Another session and another device are separate boundaries.
	if err := fence.Check("s2", "device-a", ScopeToolTerminal); !errors.Is(err, ErrDenied) {
		t.Fatal("a grant leaked to another session")
	}
	if err := fence.Check("s1", "device-b", ScopeToolTerminal); !errors.Is(err, ErrDenied) {
		t.Fatal("a device-scoped grant leaked to another device")
	}
}

func TestFenceExpiryAndRevocation(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	fence := NewFence()
	fence.now = func() time.Time { return now }

	if err := fence.Allow(Grant{
		SessionID: "s1",
		Scopes:    []Scope{ScopeToolWrite},
		ExpiresAt: now.Add(time.Minute),
		Reason:    "migration",
	}); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if err := fence.Check("s1", "", ScopeToolWrite); err != nil {
		t.Fatalf("grant not honoured: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := fence.Check("s1", "", ScopeToolWrite); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired grant honoured: %v", err)
	}

	// Revocation is immediate.
	now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if err := fence.Allow(Grant{SessionID: "s2", Scopes: []Scope{ScopeDeviceExec}, Reason: "r"}); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	fence.Revoke("s2")
	if err := fence.Check("s2", "", ScopeDeviceExec); !errors.Is(err, ErrDenied) {
		t.Fatal("revoked grant still honoured")
	}
}

// TestFenceRequiresAReason: an unreviewable grant is how least privilege erodes.
func TestFenceRequiresAReason(t *testing.T) {
	fence := NewFence()
	if err := fence.Allow(Grant{SessionID: "s1", Scopes: []Scope{ScopeToolNetwork}}); err == nil {
		t.Fatal("grant without a reason accepted")
	}
	if err := fence.Allow(Grant{SessionID: "s1"}); err == nil {
		t.Fatal("grant without scopes accepted")
	}
}

// TestBudgetAbortsRatherThanDegrades: the cap must stop the work, not reduce it. A
// later smaller charge cannot reopen it.
func TestBudgetAbortsRatherThanDegrades(t *testing.T) {
	limiter := NewLimiter(Cap{Tokens: 1000, CostMicros: 5000})
	if err := limiter.Charge(400, 1000); err != nil {
		t.Fatalf("within cap: %v", err)
	}
	err := limiter.Charge(700, 1000)
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("over cap = %v, want ErrBudgetExceeded", err)
	}
	if !limiter.Exhausted() {
		t.Fatal("limiter did not latch after exceeding the cap")
	}
	// Even a tiny charge is refused afterwards: the work is over.
	if err := limiter.Charge(1, 1); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("small charge after exhaustion = %v, want refusal", err)
	}
	// The refused charge is not recorded: over-cap usage is not "more usage", it is a
	// stopped run.
	tokens, cost := limiter.Usage()
	if tokens != 1100 || cost != 2000 {
		t.Fatalf("usage = %d/%d, want the accepted charges only", tokens, cost)
	}
}

func TestBudgetCostDimensionTripsIndependently(t *testing.T) {
	limiter := NewLimiter(Cap{CostMicros: 100})
	if err := limiter.Charge(0, 60); err != nil {
		t.Fatalf("within cost cap: %v", err)
	}
	if err := limiter.Charge(0, 60); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("cost cap = %v, want a trip", err)
	}
}

// TestSandboxIsNotTaskConfigurable: a task that could choose its own boundary would
// have none.
func TestSandboxIsNotTaskConfigurable(t *testing.T) {
	pinned := DefaultSandboxProfile("/workspace")
	if err := pinned.Validate(); err != nil {
		t.Fatalf("default profile invalid: %v", err)
	}

	requested := &SandboxProfile{Isolation: IsolationProcess, Network: true, WriteRoots: []string{"/"}}
	if _, err := Resolve(pinned, requested); !errors.Is(err, ErrTaskCannotConfigureSandbox) {
		t.Fatalf("task-supplied profile = %v, want a refusal", err)
	}

	resolved, err := Resolve(pinned, nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Isolation != IsolationContainer || resolved.Network {
		t.Fatalf("resolved = %+v, want the pinned profile", resolved)
	}
}

func TestSandboxRejectsUnisolatedProfiles(t *testing.T) {
	bad := SandboxProfile{Isolation: "none", WriteRoots: []string{"/tmp"}}
	if err := bad.Validate(); err == nil {
		t.Fatal("isolation \"none\" was accepted")
	}
	noRoots := SandboxProfile{Isolation: IsolationContainer}
	if err := noRoots.Validate(); err == nil {
		t.Fatal("a sandbox with no writable root was accepted")
	}
}
