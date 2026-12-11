package async

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// fakeLauncher records starts and lets a test decide what Cancel reports.
type fakeLauncher struct {
	mu      sync.Mutex
	seq     int
	started []StartRequest
	// running models the execution layer: ids still considered in flight.
	running map[string]bool
	// startErr is returned by every Start when set.
	startErr error
}

func newFakeLauncher() *fakeLauncher {
	return &fakeLauncher{running: make(map[string]bool)}
}

func (l *fakeLauncher) Start(_ context.Context, req StartRequest) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.startErr != nil {
		return "", l.startErr
	}
	l.seq++
	id := fmt.Sprintf("job-%d", l.seq)
	l.started = append(l.started, req)
	l.running[id] = true
	return id, nil
}

func (l *fakeLauncher) Cancel(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.running[id] {
		return false
	}
	delete(l.running, id)
	return true
}

func (l *fakeLauncher) requests() []StartRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]StartRequest(nil), l.started...)
}

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// completionRecorder counts OnComplete calls behind a mutex.
type completionRecorder struct {
	mu    sync.Mutex
	calls []Completion
}

func (r *completionRecorder) record(c Completion) {
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
}

func (r *completionRecorder) all() []Completion {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Completion(nil), r.calls...)
}

func TestServiceStartReturnsImmediatelyWhileJobRuns(t *testing.T) {
	launcher := newFakeLauncher()
	recorder := &completionRecorder{}
	svc := New(launcher, Options{Logger: testLogger(), OnComplete: recorder.record})

	startedAt := time.Now()
	job, err := svc.Start(context.Background(), StartRequest{
		Operation:   "repro",
		Instruction: "reproduce the panic",
		SessionID:   "session-1",
		Channel:     "im",
	})
	elapsed := time.Since(startedAt)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("Start took %v, want an immediate return", elapsed)
	}
	if job.ID == "" {
		t.Fatal("Start returned an empty job id")
	}
	if job.Status != StatusRunning {
		t.Fatalf("status = %q, want running", job.Status)
	}
	// The dispatch happened, and the job is still running: Start did not wait.
	if got := len(launcher.requests()); got != 1 {
		t.Fatalf("launcher saw %d starts, want 1", got)
	}
	if got := len(recorder.all()); got != 0 {
		t.Fatalf("OnComplete fired %d times before the job finished, want 0", got)
	}

	stored, ok := svc.Job(job.ID)
	if !ok {
		t.Fatal("Job() does not know the job it just started")
	}
	if stored.Operation != "repro" || stored.SessionID != "session-1" || stored.Channel != "im" {
		t.Fatalf("stored job = %+v", stored)
	}
}

func TestServiceStartRejectsEmptyOperation(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})
	if _, err := svc.Start(context.Background(), StartRequest{Operation: "   "}); !errors.Is(err, ErrInvalidOperation) {
		t.Fatalf("Start error = %v, want ErrInvalidOperation", err)
	}
}

func TestServiceStartPropagatesLauncherError(t *testing.T) {
	launcher := newFakeLauncher()
	launcher.startErr = errors.New("queue full")
	svc := New(launcher, Options{Logger: testLogger()})
	if _, err := svc.Start(context.Background(), StartRequest{Operation: "repro"}); err == nil {
		t.Fatal("Start swallowed a launcher error")
	}
}

func TestServiceCompleteUpdatesLedgerAndNotifiesOnce(t *testing.T) {
	launcher := newFakeLauncher()
	recorder := &completionRecorder{}
	svc := New(launcher, Options{Logger: testLogger(), OnComplete: recorder.record})

	job, err := svc.Start(context.Background(), StartRequest{Operation: "review", SessionID: "s1"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	completion := Completion{
		JobID:      job.ID,
		Operation:  "review",
		Status:     StatusDone,
		Output:     "no issues found",
		Attempts:   1,
		FinishedAt: time.Now(),
	}
	svc.Complete(completion)
	// A duplicate delivery must not notify twice.
	svc.Complete(completion)

	got, ok := svc.Job(job.ID)
	if !ok {
		t.Fatal("Job() lost the completed job")
	}
	if got.Status != StatusDone || got.Output != "no issues found" || got.Attempts != 1 {
		t.Fatalf("stored job = %+v", got)
	}

	calls := recorder.all()
	if len(calls) != 1 {
		t.Fatalf("OnComplete calls = %d, want exactly 1", len(calls))
	}
	if calls[0].JobID != job.ID || calls[0].Status != StatusDone {
		t.Fatalf("completion = %+v", calls[0])
	}
	if got := len(svc.running); got != 0 {
		t.Fatalf("running jobs = %d, want 0 after completion", got)
	}
}

func TestServiceCompleteDeliversUnknownJob(t *testing.T) {
	recorder := &completionRecorder{}
	svc := New(newFakeLauncher(), Options{Logger: testLogger(), OnComplete: recorder.record})

	svc.Complete(Completion{JobID: "job-ghost", Operation: "repro", Status: StatusFailed, Error: "boom"})

	calls := recorder.all()
	if len(calls) != 1 {
		t.Fatalf("OnComplete calls = %d, want 1 (a lost result is worse than an unknown id)", len(calls))
	}
	if calls[0].JobID != "job-ghost" {
		t.Fatalf("completion = %+v", calls[0])
	}
	// The ledger now knows the job even though no start was recorded.
	if job, ok := svc.Job("job-ghost"); !ok || job.Status != StatusFailed {
		t.Fatalf("job = %+v (known=%v), want a failed entry", job, ok)
	}
}

func TestServiceStopCancelsKnownJob(t *testing.T) {
	launcher := newFakeLauncher()
	svc := New(launcher, Options{Logger: testLogger()})

	job, err := svc.Start(context.Background(), StartRequest{Operation: "repro"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := svc.Stop(context.Background(), job.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stored, ok := svc.Job(job.ID)
	if !ok {
		t.Fatal("Job() lost the stopped job")
	}
	if stored.Status != StatusCanceled {
		t.Fatalf("status = %q, want canceled", stored.Status)
	}
	if stored.FinishedAt.IsZero() {
		t.Fatal("FinishedAt was not set by Stop")
	}
	// Stopping again is harmless.
	if err := svc.Stop(context.Background(), job.ID); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestServiceStopUnknownJob(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})
	if err := svc.Stop(context.Background(), "job-nope"); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("Stop error = %v, want ErrUnknownJob", err)
	}
	if err := svc.Stop(context.Background(), ""); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("Stop error for empty id = %v, want ErrUnknownJob", err)
	}
}

func TestServiceLedgerEvictsOldestCompleted(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger(), MaxCompleted: 3})

	running, err := svc.Start(context.Background(), StartRequest{Operation: "long"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	var completed []string
	for i := 0; i < 5; i++ {
		job, startErr := svc.Start(context.Background(), StartRequest{Operation: "quick"})
		if startErr != nil {
			t.Fatalf("Start %d: %v", i, startErr)
		}
		completed = append(completed, job.ID)
		svc.Complete(Completion{JobID: job.ID, Status: StatusDone, Output: "ok"})
	}

	// The three newest completions survive; the first two are evicted.
	for i, id := range completed {
		_, ok := svc.Job(id)
		wantKnown := i >= 2
		if ok != wantKnown {
			t.Fatalf("job %d (id %s) known=%v, want %v", i, id, ok, wantKnown)
		}
	}
	// A running job is never evicted.
	if _, ok := svc.Job(running.ID); !ok {
		t.Fatal("a running job was evicted")
	}
}

func TestServiceConcurrentUse(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger(), OnComplete: func(Completion) {}})

	const workers = 8
	const perWorker = 20
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				job, err := svc.Start(context.Background(), StartRequest{Operation: "repro"})
				if err != nil {
					t.Errorf("Start: %v", err)
					return
				}
				_, _ = svc.Job(job.ID)
				svc.Complete(Completion{JobID: job.ID, Status: StatusDone})
			}
		}(w)
	}
	wg.Wait()

	svc.mu.Lock()
	inLedger := len(svc.jobs)
	svc.mu.Unlock()
	if inLedger == 0 {
		t.Fatal("the ledger is empty after concurrent use")
	}
}

func TestServiceJobCopiesMetadata(t *testing.T) {
	svc := New(newFakeLauncher(), Options{Logger: testLogger()})
	metadata := map[string]string{"origin": "im"}
	job, err := svc.Start(context.Background(), StartRequest{Operation: "repro", Metadata: metadata})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	metadata["origin"] = "mutated"

	stored, _ := svc.Job(job.ID)
	if stored.Metadata["origin"] != "im" {
		t.Fatalf("metadata = %v, want the value at start time", stored.Metadata)
	}
	stored.Metadata["origin"] = "also-mutated"
	again, _ := svc.Job(job.ID)
	if again.Metadata["origin"] != "im" {
		t.Fatalf("Job() exposed the ledger map: %v", again.Metadata)
	}
}
