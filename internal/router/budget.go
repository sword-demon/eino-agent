package router

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Mode is how much model permission the triage currently has.
//
// The breaker is graduated on purpose: a budget that only switches off at 100%
// buys nothing, because the money is already spent by the time it trips. Each step
// down gives up the most expensive thing first.
type Mode string

const (
	// ModeFull allows the model triage (and the semantic duplicate layer, which is
	// itself a model call).
	ModeFull Mode = "full"
	// ModeRulesOnly drops the model triage: rules still screen, so noise stays out
	// and real reports still flow.
	ModeRulesOnly Mode = "rules_only"
	// ModeWhitelistOnly stops processing anything that is not explicitly trusted.
	// This is the last step: the system keeps working for known-good sources and
	// stays silent for the rest rather than spending on guesses.
	ModeWhitelistOnly Mode = "whitelist_only"
)

// BudgetOptions configures the triage budget breaker.
type BudgetOptions struct {
	// Window is the accounting period (default 1h). The counter resets at the
	// window boundary; a sliding window would need a full request log, which costs
	// more than the precision is worth here.
	Window time.Duration
	// Limit is the token budget for triage per window. Zero disables the breaker.
	Limit int64
	// SoftRatio is the consumed fraction at which the model triage is dropped
	// (default 0.8).
	SoftRatio float64
	// HardRatio is the consumed fraction at which only whitelisted sources are
	// processed (default 1.0).
	HardRatio float64
	// CostPerCall is the token estimate charged per triage call (default 800).
	// A real token count is only known after the call, and gating happens before
	// it — an estimate is what makes the decision possible at all.
	CostPerCall int64
	// Whitelist holds channel names or actor identities that survive the hard
	// threshold ("im:alice", "github", "ops@example.com").
	Whitelist []string
	// Now is injectable for tests.
	Now func() time.Time
}

const (
	defaultBudgetWindow      = time.Hour
	defaultSoftRatio         = 0.8
	defaultHardRatio         = 1.0
	defaultTriageCostPerCall = 800
)

// Budget is the triage budget bucket. It is separate from the worker's execution
// budget on purpose: triage protects the spend that happens *before* work starts,
// and mixing the two would let a busy execution path silently disable screening.
type Budget struct {
	window      time.Duration
	limit       int64
	softRatio   float64
	hardRatio   float64
	costPerCall int64
	whitelist   []string
	now         func() time.Time

	mu          sync.Mutex
	windowStart time.Time
	consumed    int64
	// Whichever is higher: computed at entry, refreshed as consumption grows.
	lastMode Mode
	degraded atomic.Uint64
	tripped  atomic.Uint64
}

// NewBudget builds a breaker. A zero Limit returns a breaker that always allows
// the full mode, so callers do not need a nil check.
func NewBudget(opts BudgetOptions) *Budget {
	window := opts.Window
	if window <= 0 {
		window = defaultBudgetWindow
	}
	soft := opts.SoftRatio
	if soft <= 0 || soft > 1 {
		soft = defaultSoftRatio
	}
	hard := opts.HardRatio
	if hard <= 0 || hard > 1 {
		hard = defaultHardRatio
	}
	if hard < soft {
		hard = soft
	}
	cost := opts.CostPerCall
	if cost <= 0 {
		cost = defaultTriageCostPerCall
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	budget := &Budget{
		window:      window,
		limit:       opts.Limit,
		softRatio:   soft,
		hardRatio:   hard,
		costPerCall: cost,
		whitelist:   append([]string(nil), opts.Whitelist...),
		now:         now,
	}
	budget.windowStart = now()
	budget.lastMode = ModeFull
	return budget
}

// Decision is the breaker's answer for one event.
type Decision struct {
	Mode Mode
	// Reason is a short explanation for logs and metrics.
	Reason string
	// Consumed is the fraction of the window budget already spent (0..1), and
	// Limit is 0 when the breaker is disabled.
	Consumed float64
	Limit    int64
}

// Allow decides how much model permission one event gets. It also charges the
// call, because a caller that asked and then skipped the call has still spent the
// opportunity: charging on entry is what stops a burst of events from all being
// admitted just under the threshold.
func (b *Budget) Allow(ev ChannelEvent) Decision {
	if b == nil || b.limit <= 0 {
		return Decision{Mode: ModeFull, Reason: "triage budget disabled"}
	}

	b.mu.Lock()
	now := b.now()
	if now.Sub(b.windowStart) >= b.window {
		b.windowStart = now
		b.consumed = 0
	}
	consumed := b.consumed
	ratio := clamp01(float64(consumed) / float64(b.limit))

	mode := ModeFull
	reason := "within budget"
	switch {
	case ratio >= b.hardRatio:
		mode = ModeWhitelistOnly
		reason = "hard threshold reached; only whitelisted sources are processed"
	case ratio >= b.softRatio:
		// Soft degradation gives up the model triage but keeps the rules, so
		// screening quality drops while coverage stays.
		mode = ModeRulesOnly
		reason = "soft threshold reached; triage degraded to rules"
	}
	b.lastMode = mode
	b.mu.Unlock()

	switch mode {
	case ModeWhitelistOnly:
		b.tripped.Add(1)
	case ModeRulesOnly:
		b.degraded.Add(1)
	}

	if mode != ModeWhitelistOnly {
		// Charge the call attempt even when the mode is rules-only: the recount
		// keeps the window honest about how many events tried to reach the model.
		b.mu.Lock()
		b.consumed += b.costPerCall
		consumed = b.consumed
		b.mu.Unlock()
	}

	return Decision{
		Mode:     mode,
		Reason:   reason,
		Consumed: clamp01(float64(consumed) / float64(b.limit)),
		Limit:    b.limit,
	}
}

// Whitelisted reports whether an event's channel or actor is trusted enough to
// survive the hard threshold.
func (b *Budget) Whitelisted(ev ChannelEvent) bool {
	if b == nil {
		return false
	}
	channel := strings.ToLower(strings.TrimSpace(ev.Channel))
	actor := strings.ToLower(strings.TrimSpace(ev.Actor))
	for _, entry := range b.whitelist {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == channel || entry == actor {
			return true
		}
		// "im:alice" scopes a person to a channel, which channel-only or
		// actor-only entries cannot express.
		if strings.Contains(entry, ":") {
			parts := strings.SplitN(entry, ":", 2)
			if parts[0] == channel && parts[1] == actor {
				return true
			}
		}
	}
	return false
}

// Charge records tokens spent beyond the flat per-call estimate, for a caller that
// learns the real usage after the fact.
func (b *Budget) Charge(tokens int64) {
	if b == nil || tokens <= 0 {
		return
	}
	b.mu.Lock()
	b.consumed += tokens
	b.mu.Unlock()
}

// Mode reports the current mode without charging or advancing the window.
func (b *Budget) Mode() Mode {
	if b == nil || b.limit <= 0 {
		return ModeFull
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastMode
}

// BudgetStats is the breaker's observable counters.
type BudgetStats struct {
	Degraded uint64
	Tripped  uint64
	Limit    int64
	Consumed float64
}

// Stats returns the counters and the current consumption.
func (b *Budget) Stats() BudgetStats {
	if b == nil || b.limit <= 0 {
		return BudgetStats{}
	}
	b.mu.Lock()
	consumed := clamp01(float64(b.consumed) / float64(b.limit))
	b.mu.Unlock()
	return BudgetStats{
		Degraded: b.degraded.Load(),
		Tripped:  b.tripped.Load(),
		Limit:    b.limit,
		Consumed: consumed,
	}
}
