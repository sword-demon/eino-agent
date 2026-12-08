package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingRetentionStore struct {
	mu      sync.Mutex
	cutoffs []time.Time
	calls   int64
	spans   int64
	err     error
	pruned  chan struct{}
}

func (s *recordingRetentionStore) DeleteTelemetryBefore(_ context.Context, cutoff time.Time) (int64, int64, error) {
	s.mu.Lock()
	s.cutoffs = append(s.cutoffs, cutoff)
	s.mu.Unlock()
	if s.pruned != nil {
		s.pruned <- struct{}{}
	}
	if s.err != nil {
		return 0, 0, s.err
	}
	return s.calls, s.spans, nil
}

func (s *recordingRetentionStore) recordedCutoffs() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.cutoffs...)
}

var wantCutoff = time.Date(2026, 2, 8, 12, 0, 0, 0, time.UTC)

func TestRetentionCutoffIsNowMinusDays(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	got := RetentionCutoff(now, 30)
	if !got.Equal(wantCutoff) {
		t.Fatalf("cutoff = %s, want %s", got, wantCutoff)
	}
}

func TestRetentionPrunePassesCutoff(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	store := &recordingRetentionStore{calls: 3, spans: 5}
	retention := NewRetention(store, 30, nil)
	retention.now = func() time.Time { return now }

	retention.Prune(context.Background())

	cutoffs := store.recordedCutoffs()
	if len(cutoffs) != 1 {
		t.Fatalf("prune calls = %d, want 1", len(cutoffs))
	}
	if !cutoffs[0].Equal(wantCutoff) {
		t.Fatalf("cutoff = %s, want %s", cutoffs[0], wantCutoff)
	}
}

func TestRetentionZeroDaysSkips(t *testing.T) {
	store := &recordingRetentionStore{}
	retention := NewRetention(store, 0, nil)

	retention.Prune(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		retention.Run(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return immediately with retention disabled")
	}

	if cutoffs := store.recordedCutoffs(); len(cutoffs) != 0 {
		t.Fatalf("disabled retention pruned with cutoffs %v", cutoffs)
	}
}

func TestRetentionPruneLogsFailureWithoutPanicking(t *testing.T) {
	store := &recordingRetentionStore{err: errors.New("database is locked")}
	var logs syncBuffer
	retention := NewRetention(store, 30, captureLogger(&logs))

	retention.Prune(context.Background())

	if len(store.recordedCutoffs()) != 1 {
		t.Fatal("failed prune did not attempt the delete")
	}
	if !strings.Contains(logs.String(), "database is locked") {
		t.Fatalf("failure was not logged: %s", logs.String())
	}
}

func TestRetentionPruneStaysQuietWhenCancelled(t *testing.T) {
	store := &recordingRetentionStore{err: fmt.Errorf("delete telemetry: %w", context.Canceled)}
	var logs syncBuffer
	retention := NewRetention(store, 30, captureLogger(&logs))

	retention.Prune(context.Background())

	if got := logs.String(); got != "" {
		t.Fatalf("shutdown cancellation logged as a failure: %s", got)
	}
}

func TestRetentionPruneLogsDeletedRowsAndDuration(t *testing.T) {
	store := &recordingRetentionStore{calls: 7, spans: 11}
	var logs syncBuffer
	retention := NewRetention(store, 30, captureLogger(&logs))

	retention.Prune(context.Background())

	got := logs.String()
	for _, want := range []string{"pruned telemetry", "model_calls=7", "spans=11", "duration="} {
		if !strings.Contains(got, want) {
			t.Fatalf("log %q missing %q", got, want)
		}
	}
}

func TestRetentionRunPrunesAtStartupThenOnInterval(t *testing.T) {
	store := &recordingRetentionStore{pruned: make(chan struct{}, 4)}
	retention := NewRetention(store, 1, nil)
	retention.interval = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		retention.Run(ctx)
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-store.pruned:
		case <-time.After(time.Second):
			t.Fatalf("prune %d did not run", i+1)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}
