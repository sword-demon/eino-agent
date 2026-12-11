package router

import (
	"context"
	"errors"
	"testing"
	"time"
)

// blockingDispatchers makes Handle take as long as the dispatcher allows, which is
// how a test proves the caller was not made to wait for it.
type slowDispatcher struct {
	release chan struct{}
}

func (d *slowDispatcher) Dispatch(ctx context.Context, task Task) (string, error) {
	select {
	case <-d.release:
		return task.ID, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(2 * time.Second):
		return task.ID, nil
	}
}

func (d *slowDispatcher) Close() {}

func awaitState(t *testing.T, intake *Intake, jobID string, want JobState) Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last Job
	for time.Now().Before(deadline) {
		job, ok := intake.Job(jobID)
		if !ok {
			t.Fatalf("job %s disappeared", jobID)
		}
		last = job
		if job.State == want {
			return job
		}
		if job.State == JobFailed && want != JobFailed {
			t.Fatalf("job failed before reaching %s: %s", want, job.Error)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s stayed in %s, want %s", jobID, last.State, want)
	return last
}

// TestIntakeSubmitReturnsBeforeProcessing is the whole point of the queue: the
// caller gets a handle in microseconds while the decision is still running.
func TestIntakeSubmitReturnsBeforeProcessing(t *testing.T) {
	dispatcher := &slowDispatcher{release: make(chan struct{})}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	intake := NewIntake(rt, IntakeOptions{Workers: 1})
	t.Cleanup(intake.Close)

	started := time.Now()
	job, err := intake.Submit(ChannelEvent{ID: "e1", Channel: "im", Body: "panic: boom"})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("Submit took %v; it must not wait for the decision", elapsed)
	}
	if job.State != JobPending {
		t.Fatalf("state = %q, want pending", job.State)
	}
	if len(job.ID) < 8 {
		t.Fatalf("job id %q is not usable", job.ID)
	}

	// The decision is genuinely still running: the job must not be terminal yet.
	if current, _ := intake.Job(job.ID); current.State.Terminal() {
		t.Fatalf("job finished before the dispatcher was released: %+v", current)
	}

	close(dispatcher.release)
	done := awaitState(t, intake, job.ID, JobSucceeded)
	if len(done.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want one", done.TaskIDs)
	}
}

// TestIntakeReportsFailureWithoutHanging: a decision that errors must end the job
// as failed with the reason, not leave it pending forever.
func TestIntakeReportsFailureWithoutHanging(t *testing.T) {
	rt := New(RouterOptions{Dispatcher: &fakeDispatcher{dispatchER: errors.New("queue full")}})
	intake := NewIntake(rt, IntakeOptions{Workers: 1})
	t.Cleanup(intake.Close)

	job, err := intake.Submit(ChannelEvent{ID: "e2", Channel: "im", Body: "panic"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	failed := awaitState(t, intake, job.ID, JobFailed)
	if failed.Error == "" {
		t.Fatal("failed job carries no reason")
	}
}

// TestIntakeRejectsWhenQueueFull: capacity is the one thing the sender can fix by
// retrying, so it must be reported synchronously instead of being queued forever.
func TestIntakeRejectsWhenQueueFull(t *testing.T) {
	dispatcher := &slowDispatcher{release: make(chan struct{})}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	// One worker, one queue slot: the worker holds the first event and the slot
	// holds the second, so the third cannot be accepted.
	intake := NewIntake(rt, IntakeOptions{Workers: 1, QueueSize: 1})
	t.Cleanup(func() {
		close(dispatcher.release)
		intake.Close()
	})

	accepted := 0
	for i := 0; i < 20 && accepted < 2; i++ {
		if _, err := intake.Submit(ChannelEvent{ID: "fill", Channel: "im", Body: "panic"}); err == nil {
			accepted++
			continue
		}
		time.Sleep(2 * time.Millisecond)
	}
	if accepted != 2 {
		t.Fatalf("accepted %d events, want 2 to fill the pipeline", accepted)
	}

	var overflow error
	for i := 0; i < 50; i++ {
		if _, err := intake.Submit(ChannelEvent{ID: "overflow", Channel: "im", Body: "panic"}); errors.Is(err, ErrQueueFull) {
			overflow = err
			break
		}
		time.Sleep(time.Millisecond)
	}
	if overflow == nil {
		t.Fatal("a full queue never reported ErrQueueFull")
	}
}

// TestIntakeCloseDrainsAcceptedJobs: a caller already holds a job id, so shutdown
// must finish the work it accepted instead of abandoning it as pending.
func TestIntakeCloseDrainsAcceptedJobs(t *testing.T) {
	rt := New(RouterOptions{Dispatcher: &fakeDispatcher{}})
	intake := NewIntake(rt, IntakeOptions{Workers: 1, QueueSize: 8})

	job, err := intake.Submit(ChannelEvent{ID: "drain", Channel: "im", Body: "panic"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	intake.Close()

	current, ok := intake.Job(job.ID)
	if !ok {
		t.Fatalf("job %s vanished on close", job.ID)
	}
	if !current.State.Terminal() {
		t.Fatalf("state = %q after close, want terminal", current.State)
	}
}

// TestIntakeSubscribePushesStates covers the SSE source: a subscriber sees the
// running state and the terminal one.
func TestIntakeSubscribePushesStates(t *testing.T) {
	dispatcher := &slowDispatcher{release: make(chan struct{})}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	intake := NewIntake(rt, IntakeOptions{Workers: 1})
	t.Cleanup(intake.Close)

	job, err := intake.Submit(ChannelEvent{ID: "sub", Channel: "im", Body: "panic"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	updates, cancel, ok := intake.Subscribe(job.ID)
	if !ok {
		t.Fatal("could not subscribe to a live job")
	}
	defer cancel()

	close(dispatcher.release)
	deadline := time.After(3 * time.Second)
	sawRunning, sawTerminal := false, false
	for !sawTerminal {
		select {
		case update, open := <-updates:
			if !open {
				t.Fatal("subscription closed before a terminal state")
			}
			if update.State == JobRunning {
				sawRunning = true
			}
			if update.State.Terminal() {
				sawTerminal = true
			}
		case <-deadline:
			t.Fatalf("no terminal update (running seen: %v)", sawRunning)
		}
	}
}

// TestIntakeSubmitFuncReturnsImmediately: the worker pool's sink uses this to get
// result handling off its own goroutine. The call must not run the work inline.
func TestIntakeSubmitFuncReturnsImmediately(t *testing.T) {
	dispatcher := &slowDispatcher{release: make(chan struct{})}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	intake := NewIntake(rt, IntakeOptions{Workers: 1, QueueSize: 4})
	t.Cleanup(intake.Close)

	// Occupy the single worker so the queued function cannot run yet.
	if _, err := intake.Submit(ChannelEvent{ID: "busy", Channel: "im", Body: "panic"}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	ran := make(chan struct{}, 1)
	started := time.Now()
	intake.SubmitFunc("result", func(context.Context) { ran <- struct{}{} })
	if elapsed := time.Since(started); elapsed > 50*time.Millisecond {
		t.Fatalf("SubmitFunc took %v; it must only enqueue", elapsed)
	}
	select {
	case <-ran:
		t.Fatal("the queued work ran inline")
	default:
	}

	close(dispatcher.release)
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("queued result work never ran")
	}
}

// TestIntakeCloseIsBoundedByDrainTimeout: shutdown is bounded by a number, not by
// the slowest backend call. This is the fix for the 30s tail.
func TestIntakeCloseIsBoundedByDrainTimeout(t *testing.T) {
	dispatcher := &slowDispatcher{release: make(chan struct{})}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	intake := NewIntake(rt, IntakeOptions{
		Workers:      1,
		QueueSize:    4,
		DrainTimeout: 80 * time.Millisecond,
	})

	// Queue work that will never finish on its own.
	if _, err := intake.Submit(ChannelEvent{ID: "stuck", Channel: "im", Body: "panic"}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	intake.SubmitFunc("slow result", func(ctx context.Context) {
		<-ctx.Done()
	})

	started := time.Now()
	intake.Close()
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Close took %v; the drain bound was not applied", elapsed)
	}
	close(dispatcher.release)
}
