package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// resultCollector records Sink calls behind a mutex so -race stays quiet.
type resultCollector struct {
	mu      sync.Mutex
	results []Result
}

func (c *resultCollector) sink(result Result) {
	c.mu.Lock()
	c.results = append(c.results, result)
	c.mu.Unlock()
}

func (c *resultCollector) all() []Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Result, len(c.results))
	copy(out, c.results)
	return out
}

func (c *resultCollector) byTask(id string) (Result, bool) {
	for _, result := range c.all() {
		if result.TaskID == id {
			return result, true
		}
	}
	return Result{}, false
}

// noSleep makes retry tests instant: it only observes cancellation.
func noSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// TestPoolRunsTasksInParallel proves concurrency rather than inferring it from
// elapsed time. Both runners must be *inside* their Run call before either is
// released; a pool that executes serially can never let the second one in, so
// the barrier times out instead of passing. (An elapsed-time assertion alone is
// satisfied by a serial run, because nothing actually blocks.)
func TestPoolRunsTasksInParallel(t *testing.T) {
	collector := &resultCollector{}
	entered := make(chan string, 2)
	release := make(chan struct{})
	runner := RunnerFunc(func(ctx context.Context, task Task) (string, error) {
		select {
		case entered <- task.ID:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		select {
		case <-release:
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})

	pool := New(PoolOptions{
		Runners:     Registry{"slow": runner},
		MaxParallel: 2,
		Sink:        collector.sink,
	})
	t.Cleanup(pool.Close)

	if _, err := pool.Dispatch(context.Background(), Task{Kind: "slow"}); err != nil {
		t.Fatalf("dispatch first: %v", err)
	}
	if _, err := pool.Dispatch(context.Background(), Task{Kind: "slow"}); err != nil {
		t.Fatalf("dispatch second: %v", err)
	}

	// Both tasks must be running at the same time before either may finish.
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d task(s) entered the runner; the pool is not running them in parallel", i)
		}
	}
	close(release)
	pool.Wait()

	if got := len(collector.all()); got != 2 {
		t.Fatalf("results = %d, want 2", got)
	}
}

func TestPoolIsolatesFailures(t *testing.T) {
	collector := &resultCollector{}
	pool := New(PoolOptions{
		Runners: Registry{
			"boom": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
				panic("kaboom")
			}),
			"fine": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
				return "ok", nil
			}),
		},
		MaxParallel: 2,
		Sink:        collector.sink,
		Sleep:       noSleep,
	})
	t.Cleanup(pool.Close)

	boomID, err := pool.Dispatch(context.Background(), Task{Kind: "boom"})
	if err != nil {
		t.Fatalf("dispatch boom: %v", err)
	}
	fineID, err := pool.Dispatch(context.Background(), Task{Kind: "fine"})
	if err != nil {
		t.Fatalf("dispatch fine: %v", err)
	}
	pool.Wait()

	boom, ok := collector.byTask(boomID)
	if !ok {
		t.Fatal("no result for the panicking task")
	}
	if boom.Status != StatusFailed {
		t.Fatalf("panicking task status = %q, want failed", boom.Status)
	}
	if boom.Error == "" {
		t.Fatal("panicking task reported no error text")
	}
	// A panic is permanent: retrying the same input cannot fix it.
	if boom.Attempts != 1 {
		t.Fatalf("panicking task attempts = %d, want 1", boom.Attempts)
	}

	fine, ok := collector.byTask(fineID)
	if !ok {
		t.Fatal("no result for the succeeding task")
	}
	if fine.Status != StatusOK || fine.Output != "ok" {
		t.Fatalf("succeeding task = %+v, want ok/ok", fine)
	}
	if got := len(collector.all()); got != 2 {
		t.Fatalf("results = %d, want exactly one per task", got)
	}
}

func TestPoolRetriesTransientErrors(t *testing.T) {
	collector := &resultCollector{}
	var calls atomic.Int32
	runner := RunnerFunc(func(ctx context.Context, task Task) (string, error) {
		if calls.Add(1) < 3 {
			return "", errors.New("temporary upstream failure")
		}
		return "recovered", nil
	})

	pool := New(PoolOptions{
		Runners:     Registry{"flaky": runner},
		MaxAttempts: 3,
		Backoff:     time.Millisecond,
		Sleep:       noSleep,
		Sink:        collector.sink,
	})
	t.Cleanup(pool.Close)

	id, err := pool.Dispatch(context.Background(), Task{Kind: "flaky"})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	pool.Wait()

	result, ok := collector.byTask(id)
	if !ok {
		t.Fatal("no result for the retried task")
	}
	if result.Status != StatusOK {
		t.Fatalf("status = %q, want ok (error %q)", result.Status, result.Error)
	}
	if result.Attempts != 3 {
		t.Fatalf("attempts = %d, want 3", result.Attempts)
	}
	if result.Output != "recovered" {
		t.Fatalf("output = %q, want recovered", result.Output)
	}
}

func TestPoolExhaustsRetries(t *testing.T) {
	collector := &resultCollector{}
	var calls atomic.Int32
	pool := New(PoolOptions{
		Runners: Registry{"always": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
			calls.Add(1)
			return "", errors.New("still broken")
		})},
		MaxAttempts: 3,
		Backoff:     time.Millisecond,
		Sleep:       noSleep,
		Sink:        collector.sink,
	})
	t.Cleanup(pool.Close)

	id, err := pool.Dispatch(context.Background(), Task{Kind: "always"})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	pool.Wait()

	result, _ := collector.byTask(id)
	if result.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	if result.Attempts != 3 {
		t.Fatalf("attempts = %d, want 3 (the configured ceiling)", result.Attempts)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("runner calls = %d, want 3", got)
	}
	if result.Duration < 0 {
		t.Fatalf("duration = %v", result.Duration)
	}
}

func TestPoolDoesNotRetryPermanentOrCanceled(t *testing.T) {
	cases := []struct {
		name     string
		runError error
		wantStat string
	}{
		{name: "permanent", runError: Permanent(errors.New("bad input")), wantStat: StatusFailed},
		{name: "canceled", runError: context.Canceled, wantStat: StatusFailed},
		{name: "deadline", runError: context.DeadlineExceeded, wantStat: StatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			collector := &resultCollector{}
			var calls atomic.Int32
			pool := New(PoolOptions{
				Runners: Registry{"k": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
					calls.Add(1)
					return "", tc.runError
				})},
				MaxAttempts: 5,
				Backoff:     time.Millisecond,
				Sleep:       noSleep,
				Sink:        collector.sink,
			})
			t.Cleanup(pool.Close)

			id, err := pool.Dispatch(context.Background(), Task{Kind: "k"})
			if err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			pool.Wait()

			result, _ := collector.byTask(id)
			if result.Attempts != 1 {
				t.Fatalf("attempts = %d, want 1 (not retried)", result.Attempts)
			}
			if result.Status != tc.wantStat {
				t.Fatalf("status = %q, want %q", result.Status, tc.wantStat)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("runner calls = %d, want 1", got)
			}
		})
	}
}

func TestPoolMarksCloseAsCanceled(t *testing.T) {
	collector := &resultCollector{}
	started := make(chan struct{}, 1)
	pool := New(PoolOptions{
		Runners: Registry{"blocked": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
			started <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		})},
		Sink:  collector.sink,
		Sleep: noSleep,
	})

	id, err := pool.Dispatch(context.Background(), Task{Kind: "blocked"})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	<-started
	pool.Close()

	result, ok := collector.byTask(id)
	if !ok {
		t.Fatal("closing the pool lost the result")
	}
	if result.Status != StatusCanceled {
		t.Fatalf("status = %q, want canceled", result.Status)
	}
	if result.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", result.Attempts)
	}
}

func TestPoolUnknownKindRejected(t *testing.T) {
	pool := New(PoolOptions{Runners: Registry{}})
	t.Cleanup(pool.Close)

	if _, err := pool.Dispatch(context.Background(), Task{Kind: "nope"}); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("dispatch unknown kind = %v, want ErrUnknownKind", err)
	}
	if _, err := pool.Dispatch(context.Background(), Task{}); !errors.Is(err, ErrInvalidTask) {
		t.Fatalf("dispatch empty kind = %v, want ErrInvalidTask", err)
	}
}

func TestPoolCloseStopsDispatch(t *testing.T) {
	pool := New(PoolOptions{Runners: Registry{"k": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
		return "ok", nil
	})}})
	pool.Close()
	pool.Close() // idempotent

	if _, err := pool.Dispatch(context.Background(), Task{Kind: "k"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("dispatch after close = %v, want ErrClosed", err)
	}
}

func TestPoolRejectsWhenQueueFull(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	pool := New(PoolOptions{
		Runners: Registry{"hold": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
			started <- struct{}{}
			<-release
			return "ok", nil
		})},
		MaxParallel: 1,
		QueueSize:   1,
	})
	t.Cleanup(func() {
		close(release)
		pool.Close()
	})

	// Wait for the worker to be busy, so the next dispatch is guaranteed to
	// land in the queue rather than being picked up immediately.
	if _, err := pool.Dispatch(context.Background(), Task{Kind: "hold"}); err != nil {
		t.Fatalf("dispatch first: %v", err)
	}
	<-started
	// The queue now holds exactly one pending task.
	if _, err := pool.Dispatch(context.Background(), Task{Kind: "hold"}); err != nil {
		t.Fatalf("dispatch second: %v", err)
	}
	if _, err := pool.Dispatch(context.Background(), Task{Kind: "hold"}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("dispatch beyond capacity = %v, want ErrQueueFull", err)
	}
}

func TestPoolAssignsTaskIDWhenEmpty(t *testing.T) {
	collector := &resultCollector{}
	pool := New(PoolOptions{
		Runners: Registry{"k": RunnerFunc(func(ctx context.Context, task Task) (string, error) {
			if task.ID == "" {
				t.Error("runner received a task without an id")
			}
			return "ok", nil
		})},
		Sink: collector.sink,
	})
	t.Cleanup(pool.Close)

	id, err := pool.Dispatch(context.Background(), Task{Kind: "k"})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if id == "" {
		t.Fatal("dispatch returned an empty task id")
	}
	pool.Wait()
	if _, ok := collector.byTask(id); !ok {
		t.Fatalf("result missing for assigned id %q", id)
	}
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	pool := &Pool{backoff: 200 * time.Millisecond}
	want := []time.Duration{
		200 * time.Millisecond, // before attempt 2
		400 * time.Millisecond,
		800 * time.Millisecond,
		1600 * time.Millisecond,
		3200 * time.Millisecond,
		5 * time.Second, // capped
		5 * time.Second,
	}
	for attempt, expected := range want {
		if got := pool.backoffFor(attempt + 1); got != expected {
			t.Fatalf("backoffFor(%d) = %v, want %v", attempt+1, got, expected)
		}
	}
}
