package router

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Intake decouples accepting an event from processing it.
//
// Before this existed, the gateway ran Handle inline and the worker's result sink
// called Handle inline too. Both put a decision in the request path: a slow
// decision stretched the webhook response, and a slow completion stretched the
// worker's shutdown. Intake turns the second half into queued work, so the caller
// gets an answer in microseconds and shutdown is bounded by the queue drain, not
// by a backend call.
type Intake struct {
	router *Router
	logger *slog.Logger

	queue        chan intakeItem
	workers      int
	timeout      time.Duration
	drainTimeout time.Duration

	ledger *jobLedger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// subscribers receive state changes for SSE streams.
	subMu  sync.Mutex
	subs   map[string][]chan Job
	closed bool
}

// intakeItem is one queued unit of work. Exactly one of the two forms is used:
// an event to decide, or a function to run (a finished task's result handling).
type intakeItem struct {
	jobID string
	event ChannelEvent
	work  queuedWork
}

// queuedWork is a result-handling callback. It exists because a worker's result
// sink must return immediately: notifying a channel and recording a result are
// backend work, and running them in the sink is what made shutdown wait on the
// slowest notification.
type queuedWork struct {
	label string
	run   func(ctx context.Context)
}

// IntakeOptions configures an Intake.
type IntakeOptions struct {
	// Workers bounds how many events are processed at once (default 4).
	Workers int
	// QueueSize bounds the pending queue (default 256). A full queue is rejected
	// synchronously with ErrQueueFull, which the gateway maps to 503.
	QueueSize int
	// Timeout bounds one Handle call (default 2m). A decision that hangs must not
	// pin a worker forever.
	Timeout time.Duration
	// DrainTimeout bounds how long Close waits for queued work (default 5s).
	// Shutdown is bounded by this number instead of by the slowest backend call.
	DrainTimeout time.Duration
	// Jobs bounds the status ledger.
	Jobs JobLimits
	// Logger receives operational warnings.
	Logger *slog.Logger
	// Now is injectable for tests.
	Now func() time.Time
}

const (
	defaultIntakeWorkers = 4
	defaultIntakeQueue   = 256
	defaultIntakeTimeout = 2 * time.Minute
	defaultDrainTimeout  = 5 * time.Second
)

// ErrQueueFull reports that the intake queue has no room: the sender should retry.
var ErrQueueFull = errors.New("router: event intake queue is full")

// ErrIntakeClosed reports that the intake is shutting down.
var ErrIntakeClosed = errors.New("router: event intake is closed")

// NewIntake starts the processing pool. Call Close to drain it.
func NewIntake(router *Router, opts IntakeOptions) *Intake {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = defaultIntakeWorkers
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = defaultIntakeQueue
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultIntakeTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())

	drainTimeout := opts.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = defaultDrainTimeout
	}
	intake := &Intake{
		router:       router,
		logger:       logger,
		queue:        make(chan intakeItem, queueSize),
		workers:      workers,
		timeout:      timeout,
		drainTimeout: drainTimeout,
		subs:         make(map[string][]chan Job),
		ctx:          ctx,
		cancel:       cancel,
	}
	intake.ledger = newJobLedger(opts.Jobs, opts.Now, intake.publish)

	for index := 0; index < workers; index++ {
		intake.wg.Add(1)
		go intake.work()
	}
	return intake
}

// Submit validates nothing (the channel already did) and queues one event. It
// returns as soon as the event is accepted, with the job the caller polls.
//
// Everything that can fail for a reason the sender is responsible for — signature,
// payload shape, unknown channel — has already failed before this point. What is
// left is capacity: a full queue or a closed intake, both reported to the sender
// so it retries instead of losing the event.
func (i *Intake) Submit(event ChannelEvent) (Job, error) {
	if i == nil {
		return Job{}, ErrIntakeClosed
	}
	job := i.ledger.create(event.ID, event.Channel)

	select {
	case <-i.ctx.Done():
		i.ledger.update(job.ID, func(j *Job) {
			j.State = JobFailed
			j.Error = "intake is closing"
		})
		return Job{}, ErrIntakeClosed
	case i.queue <- intakeItem{jobID: job.ID, event: event}:
		return job, nil
	default:
		// The queue is full. Mark the job failed rather than leaving a pending
		// entry nobody will ever process.
		i.ledger.update(job.ID, func(j *Job) {
			j.State = JobFailed
			j.Error = ErrQueueFull.Error()
		})
		return Job{}, ErrQueueFull
	}
}

// SubmitFunc queues a piece of result handling and returns immediately. The worker
// pool's sink uses it so that a finished task never runs its notification on the
// worker goroutine that the pool is waiting to drain.
//
// A full queue runs the work inline rather than dropping it: under pressure,
// correctness (the result is delivered) beats latency (the sink returns fast).
func (i *Intake) SubmitFunc(label string, run func(ctx context.Context)) {
	if i == nil || run == nil {
		return
	}
	item := intakeItem{work: queuedWork{label: label, run: run}}
	select {
	case <-i.ctx.Done():
		run(context.Background())
	case i.queue <- item:
	default:
		i.logger.Warn("intake queue full; running result work inline", "label", label)
		run(context.Background())
	}
}

// Job returns the current state of one job.
func (i *Intake) Job(id string) (Job, bool) {
	if i == nil {
		return Job{}, false
	}
	return i.ledger.get(id)
}

// Subscribe returns a channel of job updates for one id. The caller must call the
// returned cancel when it stops reading. A nil channel means the job is unknown or
// already terminal — the caller should read Job instead.
func (i *Intake) Subscribe(id string) (<-chan Job, func(), bool) {
	if i == nil {
		return nil, nil, false
	}
	if job, ok := i.ledger.get(id); ok && job.State.Terminal() {
		return nil, nil, false
	}
	updates := make(chan Job, 8)
	i.subMu.Lock()
	if i.closed {
		i.subMu.Unlock()
		return nil, nil, false
	}
	i.subs[id] = append(i.subs[id], updates)
	i.subMu.Unlock()

	cancel := func() {
		i.subMu.Lock()
		defer i.subMu.Unlock()
		list := i.subs[id]
		for index, candidate := range list {
			if candidate == updates {
				i.subs[id] = append(list[:index], list[index+1:]...)
				break
			}
		}
		if len(i.subs[id]) == 0 {
			delete(i.subs, id)
		}
	}
	return updates, cancel, true
}

// Close stops accepting work, drains the queue and returns. The drain is bounded
// by Timeout per in-flight job; a stuck decision cannot hold shutdown forever.
func (i *Intake) Close() {
	if i == nil {
		return
	}
	i.cancel()

	// Bounded drain: work already accepted still runs, but a slow backend cannot
	// hold shutdown. Whatever is left when the deadline passes is abandoned.
	done := make(chan struct{})
	go func() {
		i.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(i.drainTimeout):
		i.logger.Warn("intake drain timed out; abandoning queued work",
			"drain_timeout", i.drainTimeout.String())
	}

	i.subMu.Lock()
	i.closed = true
	for id, list := range i.subs {
		for _, updates := range list {
			close(updates)
		}
		delete(i.subs, id)
	}
	i.subMu.Unlock()
}

// work consumes the queue until the intake closes.
func (i *Intake) work() {
	defer i.wg.Done()
	for {
		select {
		case <-i.ctx.Done():
			// Drain what was already accepted: a caller holds a job id and will
			// poll it. Abandoning the queue would leave those jobs pending forever.
			for {
				select {
				case item := <-i.queue:
					i.process(item)
				default:
					return
				}
			}
		case item := <-i.queue:
			i.process(item)
		}
	}
}

// process runs one event through the router and records the outcome.
func (i *Intake) process(item intakeItem) {
	if item.work.run != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(i.ctx), i.timeout)
		defer cancel()
		item.work.run(ctx)
		return
	}

	i.ledger.update(item.jobID, func(job *Job) { job.State = JobRunning })

	ctx, cancel := context.WithTimeout(context.WithoutCancel(i.ctx), i.timeout)
	defer cancel()

	handled, err := i.router.Handle(ctx, item.event)
	if err != nil {
		i.ledger.update(item.jobID, func(job *Job) {
			job.State = JobFailed
			job.Error = err.Error()
		})
		i.logger.Warn("queued event failed", "job_id", item.jobID, "event_id", item.event.ID, "error", err)
		return
	}
	i.ledger.update(item.jobID, func(job *Job) {
		job.State = JobSucceeded
		job.TaskIDs = append([]string(nil), handled.TaskIDs...)
		job.Duplicate = handled.Duplicate
		job.Filtered = handled.Filtered
		job.FilterReason = handled.FilterReason
		job.CacheHit = handled.CacheHit
		job.Clarification = handled.Clarification
	})
}

// publish fans a job snapshot out to its subscribers.
func (i *Intake) publish(job Job) {
	i.subMu.Lock()
	defer i.subMu.Unlock()
	for _, updates := range i.subs[job.ID] {
		select {
		case updates <- job:
		default:
			// A slow subscriber must not block the ledger. It will read the
			// terminal state from Job on its next poll.
		}
	}
}
