package router

import (
	"testing"
	"time"
)

// TestBudgetGraduates: the breaker must step down, not switch off: rules-only at
// the soft threshold, whitelist-only at the hard one.
func TestBudgetGraduates(t *testing.T) {
	budget := NewBudget(BudgetOptions{
		Limit:       1000,
		CostPerCall: 100,
		SoftRatio:   0.8,
		HardRatio:   1.0,
	})
	event := ChannelEvent{Channel: "im", Actor: "alice"}

	// The decision reads the window *before* charging: the call that crosses a
	// threshold still gets the higher permission. That is deliberate — a threshold
	// is a warning line, not a cliff under the caller's feet.
	for i := 0; i < 8; i++ {
		if decision := budget.Allow(event); decision.Mode != ModeFull {
			t.Fatalf("call %d mode = %q, want full", i, decision.Mode)
		}
	}
	// Now at 80% consumed: the model triage is withdrawn, rules remain.
	for i := 0; i < 2; i++ {
		if decision := budget.Allow(event); decision.Mode != ModeRulesOnly {
			t.Fatalf("mode after soft threshold = %q, want rules_only", decision.Mode)
		}
	}
	// At 100%: only whitelisted sources pass.
	if decision := budget.Allow(event); decision.Mode != ModeWhitelistOnly {
		t.Fatalf("mode at 100%% = %q, want whitelist_only", decision.Mode)
	}
	stats := budget.Stats()
	if stats.Degraded == 0 || stats.Tripped == 0 {
		t.Fatalf("counters did not record the steps: %+v", stats)
	}
	if stats.Limit != 1000 || stats.Consumed < 0.9 {
		t.Fatalf("stats = %+v, want the window at limit", stats)
	}
}

// TestBudgetDisabledAllowsEverything: a zero limit must not degrade anything, so a
// deployment that never configures the breaker keeps the old behaviour.
func TestBudgetDisabledAllowsEverything(t *testing.T) {
	budget := NewBudget(BudgetOptions{})
	for i := 0; i < 1000; i++ {
		if decision := budget.Allow(ChannelEvent{}); decision.Mode != ModeFull {
			t.Fatalf("disabled breaker degraded to %q", decision.Mode)
		}
	}
	if stats := budget.Stats(); stats.Limit != 0 {
		t.Fatalf("stats = %+v, want a disabled breaker", stats)
	}
}

// TestBudgetWindowResets: the window is a period, not a lifetime.
func TestBudgetWindowResets(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	budget := NewBudget(BudgetOptions{
		Window:      time.Minute,
		Limit:       100,
		CostPerCall: 100,
		SoftRatio:   0.8,
		HardRatio:   1.0,
		Now:         func() time.Time { return now },
	})
	if decision := budget.Allow(ChannelEvent{}); decision.Mode != ModeFull {
		t.Fatalf("first call mode = %q", decision.Mode)
	}
	now = now.Add(2 * time.Minute)
	if decision := budget.Allow(ChannelEvent{}); decision.Mode != ModeFull {
		t.Fatalf("mode after the window rolled = %q, want full", decision.Mode)
	}
}

// TestBudgetWhitelistMatching: channel, actor, and channel:actor forms all select
// the same source.
func TestBudgetWhitelistMatching(t *testing.T) {
	budget := NewBudget(BudgetOptions{Whitelist: []string{"github", "ops@example.com", "im:alice"}})
	cases := []struct {
		ev   ChannelEvent
		want bool
	}{
		{ChannelEvent{Channel: "GitHub"}, true},
		{ChannelEvent{Actor: "ops@example.com"}, true},
		{ChannelEvent{Channel: "im", Actor: "alice"}, true},
		{ChannelEvent{Channel: "im", Actor: "bob"}, false},
		{ChannelEvent{Channel: "email", Actor: "ops@example.com"}, true},
	}
	for _, tc := range cases {
		if got := budget.Whitelisted(tc.ev); got != tc.want {
			t.Fatalf("Whitelisted(%+v) = %v, want %v", tc.ev, got, tc.want)
		}
	}
}

// TestBudgetChargeAcceptsRealUsage: a caller that learns the true token count can
// correct the estimate.
func TestBudgetChargeAcceptsRealUsage(t *testing.T) {
	budget := NewBudget(BudgetOptions{Limit: 1000, CostPerCall: 10})
	budget.Allow(ChannelEvent{})
	budget.Charge(500)
	if got := budget.Stats().Consumed; got < 0.5 {
		t.Fatalf("consumed = %v, want the charge reflected", got)
	}
}
