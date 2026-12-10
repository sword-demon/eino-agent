package conversation

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/store"
)

func TestQuotaGateDisabledAllowsAll(t *testing.T) {
	gate := &QuotaGate{} // nil limits would reject everything if enabled
	if err := gate.Check(context.Background(), "user-a"); err != nil {
		t.Fatalf("disabled gate rejected: %v", err)
	}
}

// newTestGate builds a gate over a fake ledger. limits are the raw
// QuotaOptions budget fields; use &testLimits{} literals inline below.
type testLimits = QuotaOptions

func newTestGate(t *testing.T, totals store.UsageTotals, sumErr error, limits testLimits) *QuotaGate {
	t.Helper()
	return NewQuotaGate(QuotaOptions{
		TokenLimit:      limits.TokenLimit,
		CostLimitMicros: limits.CostLimitMicros,
		Period:          limits.Period,
		Now:             func() time.Time { return time.Date(2026, 6, 2, 15, 0, 0, 0, time.UTC) },
		Usage: func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
			return totals, sumErr
		},
	})
}

func TestQuotaGateAllowsUnderLimits(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 900, CostMicros: 100, ModelCalls: 2}, nil,
		testLimits{TokenLimit: 1000, CostLimitMicros: 200, Period: "none"})
	if err := gate.Check(context.Background(), "user-a"); err != nil {
		t.Fatalf("under limits rejected: %v", err)
	}
}

func TestQuotaGateRejectsTokenOverage(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 1001, CostMicros: 0, ModelCalls: 1}, nil,
		testLimits{TokenLimit: 1000, Period: "none"})
	err := gate.Check(context.Background(), "user-a")
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Token.Limit != 1000 || quotaErr.Token.Observed != 1001 {
		t.Fatalf("token detail = %+v", quotaErr.Token)
	}
	if quotaErr.Cost != nil {
		t.Fatalf("cost detail = %+v, want nil", quotaErr.Cost)
	}
	if quotaErr.Period != "none" || quotaErr.ResetAt != nil {
		t.Fatalf("period = %q, reset = %v", quotaErr.Period, quotaErr.ResetAt)
	}
}

func TestQuotaGateRejectsCostOverage(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 10, CostMicros: 201, ModelCalls: 1}, nil,
		testLimits{CostLimitMicros: 200, Period: "none"})
	err := gate.Check(context.Background(), "user-a")
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Cost.Limit != 200 || quotaErr.Cost.Observed != 201 {
		t.Fatalf("cost detail = %+v", quotaErr.Cost)
	}
	if quotaErr.Token != nil {
		t.Fatalf("token detail = %+v, want nil", quotaErr.Token)
	}
}

func TestQuotaGateRejectsBothOverages(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 2000, CostMicros: 500, ModelCalls: 3}, nil,
		testLimits{TokenLimit: 1000, CostLimitMicros: 200, Period: "none"})
	err := gate.Check(context.Background(), "user-a")
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Token == nil || quotaErr.Cost == nil {
		t.Fatalf("details = %+v, want both dimensions reported", quotaErr)
	}
}

func TestQuotaGateDailyWindow(t *testing.T) {
	// Usage at 15:00 must only aggregate the calls of that local day.
	var gotFrom, gotTo time.Time
	gate := NewQuotaGate(QuotaOptions{
		TokenLimit: 1000,
		Period:     "daily",
		Now:        func() time.Time { return time.Date(2026, 6, 2, 15, 0, 0, 0, time.UTC) },
		Usage: func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
			gotFrom, gotTo = from, to
			return store.UsageTotals{TotalTokens: 1001}, nil
		},
	})
	err := gate.Check(context.Background(), "user-a")
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("err = %v, want quota exceeded", err)
	}
	wantDayStart := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	wantDayEnd := wantDayStart.Add(24 * time.Hour)
	if !gotFrom.Equal(wantDayStart) || !gotTo.Equal(wantDayEnd) {
		t.Fatalf("window = [%v, %v), want [%v, %v)", gotFrom, gotTo, wantDayStart, wantDayEnd)
	}
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) || quotaErr.ResetAt == nil || !quotaErr.ResetAt.Equal(wantDayEnd) {
		t.Fatalf("reset = %v, want %v", quotaErr.ResetAt, wantDayEnd)
	}
	if quotaErr.Period != "daily" {
		t.Fatalf("period = %q, want daily", quotaErr.Period)
	}
}

func TestQuotaGateUnboundedWindowHasNoReset(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 1001}, nil,
		testLimits{TokenLimit: 1000, Period: "none"})
	err := gate.Check(context.Background(), "user-a")
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.ResetAt != nil {
		t.Fatalf("reset = %v, want nil for unbounded period", quotaErr.ResetAt)
	}
}

func TestQuotaGateFailsOpenOnUsageError(t *testing.T) {
	var logged []string
	gate := newTestGate(t, store.UsageTotals{}, errors.New("db down"),
		testLimits{TokenLimit: 1, CostLimitMicros: 1, Period: "none"})
	gate.logger = slog.New(slog.NewTextHandler(&lineWriter{lines: &logged}, nil))
	if err := gate.Check(context.Background(), "user-a"); err != nil {
		t.Fatalf("usage error should fail open, got %v", err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "quota check failed") {
		t.Fatalf("logged = %v, want one fail-open warning", logged)
	}
}

type lineWriter struct{ lines *[]string }

func (w *lineWriter) Write(p []byte) (int, error) {
	*w.lines = append(*w.lines, string(p))
	return len(p), nil
}

func TestQuotaGateNilUsageFailsOpen(t *testing.T) {
	gate := NewQuotaGate(QuotaOptions{TokenLimit: 1, Period: "none"}) // no Usage fn
	if err := gate.Check(context.Background(), "user-a"); err != nil {
		t.Fatalf("nil usage fn should fail open, got %v", err)
	}
}

func TestQuotaGateScopesUsageToUser(t *testing.T) {
	// The ledger is per user: A's overage must never reject B.
	gate := NewQuotaGate(QuotaOptions{
		TokenLimit: 1000,
		Period:     "none",
		Now:        func() time.Time { return time.Date(2026, 6, 2, 15, 0, 0, 0, time.UTC) },
		Usage: func(_ context.Context, userID string, _, _ time.Time) (store.UsageTotals, error) {
			if userID == "user-a" {
				return store.UsageTotals{TotalTokens: 1001}, nil
			}
			return store.UsageTotals{TotalTokens: 10}, nil
		},
	})
	if err := gate.Check(context.Background(), "user-a"); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("user-a err = %v, want quota exceeded", err)
	}
	if err := gate.Check(context.Background(), "user-b"); err != nil {
		t.Fatalf("user-b rejected by another user's usage: %v", err)
	}
	if status := gate.Status(context.Background(), "user-b"); status.Observed.TotalTokens != 10 {
		t.Fatalf("user-b observed = %d, want 10", status.Observed.TotalTokens)
	}
}

func TestQuotaExceededErrorCarriesScope(t *testing.T) {
	gate := newTestGate(t, store.UsageTotals{TotalTokens: 1001}, nil,
		testLimits{TokenLimit: 1000, Period: "none"})
	err := gate.Check(context.Background(), "user-a")
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Scope != QuotaScope {
		t.Fatalf("scope = %q, want %q", quotaErr.Scope, QuotaScope)
	}
}
