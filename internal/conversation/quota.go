package conversation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
)

// ErrQuotaExceeded rejects a turn that would spend beyond the configured
// budget. Use errors.As with *QuotaExceededError for the details.
var ErrQuotaExceeded = errors.New("quota exceeded")

// QuotaScope labels the budget domain. Limits apply per user (P9): one user
// exhausting a budget never rejects another user's turn.
const QuotaScope = "user"

// QuotaStatus is the GET /api/quota snapshot: the configured budget, the
// window's observed usage, and what is left. A disabled quota reports
// Enabled=false and nothing else.
type QuotaStatus struct {
	Enabled         bool
	Period          string
	TokenLimit      int64
	CostLimitMicros int64
	Observed        store.UsageTotals
	Remaining       store.UsageTotals
	ResetAt         *time.Time
}

// UsageFunc aggregates one user's model-call ledger over [from, to). Zero
// from/to mean unbounded. It is the seam that keeps the gate free of store
// details.
type UsageFunc func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error)

// QuotaDimension is one exceeded quota dimension: the configured limit and
// what the ledger already shows.
type QuotaDimension struct {
	Limit    int64 `json:"limit"`
	Observed int64 `json:"observed"`
}

// QuotaExceededError carries everything the HTTP layer needs to explain a
// rejection: which dimension tripped, what was observed against the limit,
// and when a daily window resets. Token and Cost are nil when not exceeded.
type QuotaExceededError struct {
	Scope   string
	Period  string
	Token   *QuotaDimension
	Cost    *QuotaDimension
	ResetAt *time.Time
}

func (e *QuotaExceededError) Unwrap() error { return ErrQuotaExceeded }

func (e *QuotaExceededError) Error() string {
	parts := make([]string, 0, 2)
	if e.Token != nil {
		parts = append(parts, fmt.Sprintf("token %d/%d", e.Token.Observed, e.Token.Limit))
	}
	if e.Cost != nil {
		parts = append(parts, fmt.Sprintf("cost %d/%d micros", e.Cost.Observed, e.Cost.Limit))
	}
	return fmt.Sprintf("quota exceeded: %s; %s", e.Period, strings.Join(parts, ", "))
}

// QuotaOptions wires a QuotaGate together. Usage is required for an active
// gate; Now is optional (defaults to time.Now) and exists for tests.
type QuotaOptions struct {
	TokenLimit      int64
	CostLimitMicros int64
	Period          string
	Now             func() time.Time
	Usage           UsageFunc
	// Logger receives the fail-open warnings; nil falls back to slog.Default().
	Logger *slog.Logger
}

// QuotaGate checks the accumulated usage from the model_calls ledger against
// the configured budget before a turn starts. A nil gate never rejects:
// callers treat it as "quota disabled". Usage-source failures fail open with
// a warning — the quota is a protection mechanism and must never lock the
// service (spec: telemetry failures never change what the user sees).
type QuotaGate struct {
	tokenLimit      int64
	costLimitMicros int64
	period          string
	now             func() time.Time
	usage           UsageFunc
	logger          *slog.Logger
}

// NewQuotaGate builds a gate from the options. The returned gate is never
// nil; a disabled quota is expressed by not installing a gate on the service.
func NewQuotaGate(opts QuotaOptions) *QuotaGate {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &QuotaGate{
		tokenLimit:      opts.TokenLimit,
		costLimitMicros: opts.CostLimitMicros,
		period:          opts.Period,
		now:             opts.Now,
		usage:           opts.Usage,
		logger:          logger,
	}
}

// Check rejects the user's turn when either dimension is over its limit.
// Errors from the usage source are logged and swallowed: the turn proceeds
// (fail open).
func (g *QuotaGate) Check(ctx context.Context, userID string) error {
	if g == nil || (g.tokenLimit == 0 && g.costLimitMicros == 0) {
		return nil
	}
	if g.usage == nil {
		return nil
	}
	from, to, resetAt := g.window(g.nowOrNow())
	totals, err := g.usage(ctx, userID, from, to)
	if err != nil {
		g.logger.Warn("quota check failed; failing open", "error", err, "period", g.period)
		return nil
	}
	exceeded := &QuotaExceededError{Scope: QuotaScope, Period: g.period}
	if g.tokenLimit > 0 && totals.TotalTokens > g.tokenLimit {
		exceeded.Token = &QuotaDimension{Limit: g.tokenLimit, Observed: totals.TotalTokens}
	}
	if g.costLimitMicros > 0 && totals.CostMicros > g.costLimitMicros {
		exceeded.Cost = &QuotaDimension{Limit: g.costLimitMicros, Observed: totals.CostMicros}
	}
	if exceeded.Token == nil && exceeded.Cost == nil {
		return nil
	}
	exceeded.ResetAt = resetAt
	attrs := []any{"scope", exceeded.Scope, "period", g.period}
	if exceeded.Token != nil {
		attrs = append(attrs, "token_limit", exceeded.Token.Limit, "token_observed", exceeded.Token.Observed)
	}
	if exceeded.Cost != nil {
		attrs = append(attrs, "cost_limit_micros", exceeded.Cost.Limit, "cost_observed_micros", exceeded.Cost.Observed)
	}
	if resetAt != nil {
		attrs = append(attrs, "reset_at", resetAt.Format(time.RFC3339))
	}
	g.logger.Warn("quota exceeded", attrs...)
	if recorder := telemetry.RecorderFrom(ctx); recorder != nil {
		recorder.RecordQuotaRejected(ctx, exceeded.Scope)
	}
	return exceeded
}

// window returns [from, to) plus the reset time for a daily period. "none"
// uses the unbounded window (zero from/to) and never resets.
func (g *QuotaGate) window(now time.Time) (time.Time, time.Time, *time.Time) {
	if g.period != "daily" {
		return time.Time{}, time.Time{}, nil
	}
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// Normalizing through time.Date keeps reset_at at midnight even on DST
	// days, where adding 24 hours would land at 23:00 or 01:00.
	dayEnd := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	return dayStart, dayEnd, &dayEnd
}

// Status snapshots the user's current window usage and remaining budget for
// GET /api/quota. A disabled gate (or one without a usage source) reports
// Enabled=false. Usage-source errors fail open here too: the status endpoint
// then shows zero observed usage rather than a 500.
func (g *QuotaGate) Status(ctx context.Context, userID string) QuotaStatus {
	if g == nil || g.usage == nil || (g.tokenLimit == 0 && g.costLimitMicros == 0) {
		return QuotaStatus{Enabled: false}
	}
	from, to, resetAt := g.window(g.nowOrNow())
	totals, err := g.usage(ctx, userID, from, to)
	if err != nil {
		g.logger.Warn("quota status failed; reporting zero usage", "error", err, "period", g.period)
		totals = store.UsageTotals{}
	}
	remaining := store.UsageTotals{
		TotalTokens: max(g.tokenLimit-totals.TotalTokens, 0),
		CostMicros:  max(g.costLimitMicros-totals.CostMicros, 0),
		ModelCalls:  0,
	}
	return QuotaStatus{
		Enabled:         true,
		Period:          g.period,
		TokenLimit:      g.tokenLimit,
		CostLimitMicros: g.costLimitMicros,
		Observed:        totals,
		Remaining:       remaining,
		ResetAt:         resetAt,
	}
}

func (g *QuotaGate) nowOrNow() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}
