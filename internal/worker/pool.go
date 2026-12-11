package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Tunables. Defaults keep the pool useful without configuration; the caps
// exist so a misconfigured backoff cannot park a task for hours.
const (
	defaultMaxParallel = 4
	defaultMaxAttempts = 3
	defaultBackoff     = 200 * time.Millisecond
	defaultQueueSize   = 64
	maxBackoff         = 5 * time.Second
)

// PoolOptions configures a Pool. Zero values take the documented defaults.
type PoolOptions struct {
	// Runners is required: it names the task kinds the pool accepts.
	Runners Registry
	// MaxParallel bounds how many tasks run at once (default 4).
	MaxParallel int
	// MaxAttempts is the total tries per task, including the first (default 3).
	MaxAttempts int
	// Backoff is the base delay between attempts; it doubles after each
	// failure and is capped at 5s (default 200ms).
	Backoff time.Duration
	// QueueSize bounds the pending queue (default 64). Dispatch rejects with
	// ErrQueueFull when it is full instead of blocking the caller.
	QueueSize int
	// Sink receives exactly one Result per submitted task. Nil is allowed.
	Sink func(Result)
	// Logger receives operational warnings. Nil falls back to slog.Default().
	Logger *slog.Logger
	// Now and Sleep are injectable for tests.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// Pool runs tasks on a bounded set of workers. The queue decouples dispatch
// (which must never block on a slow task) from execution, and a worker only
// leaves after draining what was already accepted, so every submitted task
// still reports its Result when the pool closes.
type Pool struct {
	runners     Registry
	maxAttempts int
	backoff     time.Duration
	sink        func(Result)
	logger      *slog.Logger
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error

	ctx    context.Context
	cancel context.CancelFunc
	queue  chan Task

	mu      sync.Mutex
	cond    *sync.Cond
	pending int
	closed  bool
	// queued holds ids that are in the queue but not yet picked up by a
	// worker; cancels holds the cancel func of every task currently running.
	// Both are guarded by mu so Cancel can tell "queued", "running" and
	// "unknown or already finished" apart without draining the channel.
	queued          map[string]struct{}
	cancels         map[string]context.CancelFunc
	canceledPending map[string]struct{}
}

// New builds a pool and starts its workers. It never returns nil; a pool with
// no runners simply rejects every dispatch with ErrUnknownKind.
func New(opts PoolOptions) *Pool {
	maxParallel := opts.MaxParallel
	if maxParallel <= 0 {
		maxParallel = defaultMaxParallel
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	backoff := opts.Backoff
	if backoff <= 0 {
		backoff = defaultBackoff
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	runners := opts.Runners
	if runners == nil {
		runners = Registry{}
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		runners:         runners,
		maxAttempts:     maxAttempts,
		backoff:         backoff,
		sink:            opts.Sink,
		logger:          logger,
		now:             now,
		sleep:           sleep,
		ctx:             ctx,
		cancel:          cancel,
		queue:           make(chan Task, queueSize),
		queued:          make(map[string]struct{}, queueSize),
		cancels:         make(map[string]context.CancelFunc),
		canceledPending: make(map[string]struct{}),
	}
	p.cond = sync.NewCond(&p.mu)
	for i := 0; i < maxParallel; i++ {
		go p.work()
	}
	return p
}

// Dispatch queues one task and returns its id without waiting for execution.
// An empty task ID is filled in here so the caller always has a handle.
func (p *Pool) Dispatch(ctx context.Context, task Task) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if task.Kind == "" {
		return "", fmt.Errorf("%w: kind is required", ErrInvalidTask)
	}
	// Validate before queueing: an unknown kind is a caller bug, not load.
	if _, err := p.runners.Get(task.Kind); err != nil {
		return "", err
	}
	if task.ID == "" {
		task.ID = p.newID()
	}

	// The send and the closed flag share the lock, so Close cannot race a
	// task into a queue whose workers have already stopped.
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", ErrClosed
	}
	select {
	case p.queue <- task:
		p.pending++
		p.queued[task.ID] = struct{}{}
		return task.ID, nil
	default:
		return "", ErrQueueFull
	}
}

// Cancel stops a queued or running task by id. It reports whether the task was
// known to the pool (queued or running). Cancelled tasks report StatusCanceled
// through the Sink exactly once, like any other outcome.
//
// A queued task is deliberately not pulled back out of the channel: removing an
// item from the middle of a channel is impossible without draining it, and a
// drain would corrupt the pending count Wait and Close depend on. The id is
// marked instead and runTask turns it into a cancelled result without ever
// starting the runner.
func (p *Pool) Cancel(taskID string) bool {
	if taskID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cancel, running := p.cancels[taskID]; running {
		cancel()
		return true
	}
	if _, queued := p.queued[taskID]; queued {
		p.canceledPending[taskID] = struct{}{}
		return true
	}
	return false
}

// forgetRunning drops a task's cancel handle. Called once the outcome is fixed
// so Cancel reports false for a task that is already reporting its result.
func (p *Pool) forgetRunning(taskID string) {
	p.mu.Lock()
	delete(p.cancels, taskID)
	p.mu.Unlock()
}

// Wait blocks until every submitted task has finished. It is for tests and
// graceful shutdown; Close already waits.
func (p *Pool) Wait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.pending > 0 {
		p.cond.Wait()
	}
}

// Close cancels running tasks, drains the queue and returns once every
// submitted task has reported its Result. It is idempotent.
//
// A Runner that ignores its context can delay Close; the contract is that
// Runners honour cancellation.
func (p *Pool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()

	p.cancel()
	p.Wait()
}

// work consumes the queue until the pool is closed and the queue is drained.
// Draining matters: a task accepted before Close must still produce a Result,
// otherwise the Sink would silently miss it.
func (p *Pool) work() {
	for {
		select {
		case <-p.ctx.Done():
			for {
				select {
				case task := <-p.queue:
					p.runTask(task)
				default:
					return
				}
			}
		case task := <-p.queue:
			p.runTask(task)
		}
	}
}

// runTask executes one task, retrying transient failures, and reports exactly
// one Result. The task gets its own child context so cancelling it cannot
// affect any other task.
func (p *Pool) runTask(task Task) {
	started := p.now()
	// The child context is the cancellation handle of this task; cancelling it
	// cannot touch any other task.
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	defer p.forgetRunning(task.ID)

	// Claim the task: the queued→running transition and the cancellation check
	// happen under one lock. Cancel therefore either marks the id before this
	// point (and the runner never starts) or finds the cancel func above (and
	// the runner is interrupted) — nothing falls between the two cases.
	p.mu.Lock()
	delete(p.queued, task.ID)
	_, canceledBeforeStart := p.canceledPending[task.ID]
	if canceledBeforeStart {
		delete(p.canceledPending, task.ID)
	} else {
		p.cancels[task.ID] = cancel
	}
	p.mu.Unlock()

	if canceledBeforeStart {
		// The runner never ran, so Attempts stays 0: reporting 1 would claim an
		// attempt that produced no side effects and no output.
		p.forgetRunning(task.ID)
		finished := p.now()
		p.emit(Result{
			TaskID:     task.ID,
			Kind:       task.Kind,
			Status:     StatusCanceled,
			StartedAt:  started,
			FinishedAt: finished,
			Duration:   finished.Sub(started),
		})
		p.finish()
		return
	}

	runner, err := p.runners.Get(task.Kind)
	output := ""
	attempts := 0
	status := StatusOK

	if err != nil {
		// Dispatch already validated the kind; this only guards a registry
		// mutated behind the pool's back.
		status = StatusFailed
	} else {
		for {
			attempts++
			output, err = p.runOnce(ctx, runner, task)
			if err == nil {
				status = StatusOK
				break
			}
			// A cancelled parent means the pool is closing or the caller
			// gave up: report canceled, never a failure.
			if ctx.Err() != nil {
				status = StatusCanceled
				break
			}
			if !retryable(err) || attempts >= p.maxAttempts {
				status = StatusFailed
				break
			}
			if sleepErr := p.sleep(ctx, p.backoffFor(attempts)); sleepErr != nil {
				status = StatusCanceled
				break
			}
		}
	}

	// The outcome is fixed from here on: stop offering the cancel handle so a
	// later Cancel reports false instead of "cancelling" a task that is about
	// to report an outcome it already decided.
	p.forgetRunning(task.ID)
	finished := p.now()
	result := Result{
		TaskID:     task.ID,
		Kind:       task.Kind,
		Status:     status,
		Attempts:   attempts,
		StartedAt:  started,
		FinishedAt: finished,
		Duration:   finished.Sub(started),
	}
	if status == StatusOK {
		result.Output = output
	} else if err != nil {
		result.Error = err.Error()
	}
	p.emit(result)
	p.finish()
}

// runOnce runs the runner once, converting a panic into a permanent error so
// the pool (and the process) survive it.
func (p *Pool) runOnce(ctx context.Context, runner Runner, task Task) (output string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			p.logger.Error("task panicked", "task_id", task.ID, "kind", task.Kind, "panic", recovered)
			err = Permanent(&panicError{value: recovered})
			output = ""
		}
	}()
	return runner.Run(ctx, task)
}

// retryable reports whether another attempt can plausibly succeed. Cancellation
// and deadlines are terminal, and Permanent marks everything else that is.
func retryable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return !isPermanent(err)
}

// backoffFor returns the delay before attempt+1: base doubled per completed
// attempt, capped at maxBackoff.
func (p *Pool) backoffFor(attempt int) time.Duration {
	delay := p.backoff
	for i := 1; i < attempt; i++ {
		if delay >= maxBackoff/2 {
			return maxBackoff
		}
		delay *= 2
	}
	if delay > maxBackoff {
		return maxBackoff
	}
	return delay
}

// finish decrements the pending counter and wakes Wait.
func (p *Pool) finish() {
	p.mu.Lock()
	if p.pending > 0 {
		p.pending--
	}
	p.cond.Broadcast()
	p.mu.Unlock()
}

// emit hands the result to the Sink. A panicking Sink must not take a worker
// down with it, so it is isolated like the runner is.
func (p *Pool) emit(result Result) {
	if p.sink == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			p.logger.Error("result sink panicked", "task_id", result.TaskID, "panic", recovered)
		}
	}()
	p.sink(result)
}

// newID builds a process-unique task id. It is not a UUID: the pool only needs
// uniqueness within one process, and a timestamp plus counter is cheaper.
func (p *Pool) newID() string {
	return fmt.Sprintf("task-%d-%d", p.now().UnixNano(), idSeq.Add(1))
}

// sleepCtx waits for d or until ctx is done, whichever comes first.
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
