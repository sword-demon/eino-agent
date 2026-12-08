package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// RetentionStore is the persistence capability the cleaner needs. It is
// satisfied by *store.Store.
type RetentionStore interface {
	DeleteTelemetryBefore(ctx context.Context, cutoff time.Time) (int64, int64, error)
}

// defaultRetentionInterval is how often the cleaner runs after startup.
const defaultRetentionInterval = 24 * time.Hour

// Retention deletes telemetry older than a fixed number of days. Zero days
// disables it: records are kept forever.
type Retention struct {
	store    RetentionStore
	days     int
	logger   *slog.Logger
	now      func() time.Time
	interval time.Duration
}

// NewRetention builds a cleaner. A nil logger falls back to slog.Default.
func NewRetention(store RetentionStore, days int, logger *slog.Logger) *Retention {
	if logger == nil {
		logger = slog.Default()
	}
	return &Retention{
		store:    store,
		days:     days,
		logger:   logger,
		now:      time.Now,
		interval: defaultRetentionInterval,
	}
}

// RetentionCutoff is the oldest instant that survives a retention window.
func RetentionCutoff(now time.Time, days int) time.Time {
	return now.Add(-time.Duration(days) * 24 * time.Hour)
}

// Run prunes once at startup, then every interval until ctx is cancelled.
// Retention is disabled when days is zero, in which case Run returns at once.
func (r *Retention) Run(ctx context.Context) {
	if !r.enabled() {
		return
	}
	r.Prune(ctx)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Prune(ctx)
		}
	}
}

// enabled reports whether the cleaner should do any work at all.
func (r *Retention) enabled() bool { return r != nil && r.days > 0 }

// Prune deletes rows older than the retention window. Failure is logged only:
// cleanup must never stop the server. A prune cut short by shutdown is expected
// and stays quiet.
func (r *Retention) Prune(ctx context.Context) {
	if !r.enabled() {
		return
	}
	started := r.now()
	cutoff := RetentionCutoff(started, r.days)
	calls, spans, err := r.store.DeleteTelemetryBefore(ctx, cutoff)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		r.logger.Warn("prune telemetry", "error", err, "cutoff", cutoff)
		return
	}
	r.logger.Info("pruned telemetry",
		"model_calls", calls,
		"spans", spans,
		"cutoff", cutoff,
		"duration", r.now().Sub(started),
	)
}
