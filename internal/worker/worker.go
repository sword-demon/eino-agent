// Package worker runs dispatched tasks in isolation: every task gets its own
// goroutine and child context, a panic is contained instead of crashing the
// process, transient errors are retried with exponential backoff, and every
// submitted task reports exactly one Result.
//
// It depends on the standard library only. The router package defines its own
// identically shaped Task and Result types rather than importing this one,
// because neither package may import the other; the conversion lives in the
// composition root (cmd/server).
package worker

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// Task is one unit of work handed to a Runner. ID is assigned by the pool when
// the caller leaves it empty; Channel and EventID tie the task back to the
// event that produced it so results can be routed to the right place.
type Task struct {
	ID          string
	Kind        string
	Instruction string
	Channel     string
	EventID     string
	// Priority is carried through to the Runner and the Result. The queue is
	// FIFO today; the field exists so a scheduler can order by it later
	// without changing the call sites.
	Priority int
	Metadata map[string]string
}

// Task status values. A Result always carries exactly one of them.
const (
	StatusOK       = "ok"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
)

// Result is the outcome of one task. Attempts counts the runs that actually
// started; Duration is wall time from the first attempt to the last.
type Result struct {
	TaskID     string
	Kind       string
	Status     string
	Output     string
	Error      string
	Attempts   int
	StartedAt  time.Time
	FinishedAt time.Time
	Duration   time.Duration
}

// Runner executes one task. It must honour ctx: the pool cancels it when the
// task is abandoned or the pool closes.
type Runner interface {
	Run(ctx context.Context, task Task) (string, error)
}

// RunnerFunc adapts a plain function to Runner.
type RunnerFunc func(ctx context.Context, task Task) (string, error)

// Run implements Runner.
func (f RunnerFunc) Run(ctx context.Context, task Task) (string, error) { return f(ctx, task) }

// Registry maps a task kind to its Runner. A kind missing here is unknown and
// is rejected at dispatch time, before anything is queued.
type Registry map[string]Runner

// Get resolves one kind, naming the unknown kind in the error.
func (r Registry) Get(kind string) (Runner, error) {
	runner, ok := r[kind]
	if !ok || runner == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	return runner, nil
}

// Sentinel errors callers branch on.
var (
	// ErrUnknownKind means no Runner is registered for the task's kind.
	ErrUnknownKind = errors.New("worker: unknown task kind")
	// ErrQueueFull means the pending queue is at capacity. Dispatch never
	// blocks on a full queue: reject so the caller can shed load.
	ErrQueueFull = errors.New("worker: queue full")
	// ErrClosed means the pool was closed and accepts no new tasks.
	ErrClosed = errors.New("worker: pool closed")
	// ErrInvalidTask means the task cannot be dispatched at all.
	ErrInvalidTask = errors.New("worker: invalid task")
)

// permanentError marks an error that retrying cannot fix.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }

func (e *permanentError) Unwrap() error { return e.err }

// Permanent wraps err so the pool performs exactly one attempt. Runner authors
// use it for deterministic failures (bad input, missing resource).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// isPermanent reports whether err was wrapped with Permanent.
func isPermanent(err error) bool {
	var perm *permanentError
	return errors.As(err, &perm)
}

// panicError reports a recovered panic. It is permanent: a panic is a bug, not
// a transient condition, so retrying the same input cannot help.
type panicError struct{ value any }

func (e *panicError) Error() string { return fmt.Sprintf("worker: task panicked: %v", e.value) }

// idSeq keeps generated ids unique within a process even when two tasks are
// created in the same nanosecond.
var idSeq atomic.Uint64
