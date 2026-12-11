// Package async runs the long operations a model asks for in the background and
// hands their completions back as events.
//
// The point of the whole layer is that a tool call returns immediately: start
// answers "running", the ReAct loop stays free to take the next instruction,
// and the execution layer runs the job meanwhile. Results come back through
// Complete and are turned into a router event by the composition root, which is
// what closes the loop.
//
// The package deliberately does not import internal/router: it knows nothing
// about channels, decisions or dispatch. It reaches the execution layer only
// through the Launcher interface, so a test can drive it with a ten-line fake.
package async

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Status is the lifecycle state of one job.
type Status string

const (
	StatusRunning  Status = "running"
	StatusDone     Status = "done"
	StatusFailed   Status = "failed"
	StatusCanceled Status = "canceled"
)

// Job is one long-running operation started by the model and tracked
// independently of the turn that started it.
type Job struct {
	ID         string
	Operation  string
	SessionID  string
	Channel    string
	Metadata   map[string]string
	Status     Status
	Output     string
	Error      string
	Attempts   int
	StartedAt  time.Time
	FinishedAt time.Time
}

// StartRequest is what the model supplies when it launches a job.
type StartRequest struct {
	Operation   string
	SessionID   string
	Channel     string
	Instruction string
	Metadata    map[string]string
}

// Launcher starts work without waiting for it and can stop it by id. The
// returned id becomes the job id, so the execution layer's own task id is the
// key both layers correlate on.
type Launcher interface {
	Start(ctx context.Context, req StartRequest) (string, error)
	Cancel(id string) bool
}

// Completion is one finished job, as delivered by the execution layer.
type Completion struct {
	JobID      string
	Operation  string
	Status     Status
	Output     string
	Error      string
	Attempts   int
	StartedAt  time.Time
	FinishedAt time.Time
}

// Options configures a Service.
type Options struct {
	// MaxCompleted bounds the finished jobs kept in the ledger; 0 uses the
	// default. Running jobs are never evicted.
	MaxCompleted int
	// Now is injectable for tests.
	Now func() time.Time
	// Logger receives operational warnings. Nil falls back to slog.Default().
	Logger *slog.Logger
	// OnComplete, when set, is called exactly once per finished job. It is the
	// seam that turns a completion into a router event.
	OnComplete func(Completion)
}

// defaultMaxCompleted keeps a useful recent history without letting a long-lived
// process accumulate jobs forever.
const defaultMaxCompleted = 256

// ErrUnknownJob is returned when a job id was never started (or was already
// evicted from the ledger).
var ErrUnknownJob = errors.New("async: unknown job")

// ErrInvalidOperation is returned when a start request names no operation.
var ErrInvalidOperation = errors.New("async: operation is required")

// errNoLauncher guards a Service built without an execution layer.
var errNoLauncher = errors.New("async: no launcher configured")

// Service is the model-facing job ledger: it starts jobs through the Launcher,
// stops them, and records their completions.
type Service struct {
	launcher   Launcher
	now        func() time.Time
	logger     *slog.Logger
	onComplete func(Completion)

	mu           sync.Mutex
	jobs         map[string]Job
	running      map[string]struct{}
	finished     map[string]struct{}
	completedIDs []string
	maxCompleted int
}

// New builds a service. A nil launcher is allowed but rejects every Start with
// an error, which keeps construction order simple in the composition root.
func New(launcher Launcher, opts Options) *Service {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	maxCompleted := opts.MaxCompleted
	if maxCompleted <= 0 {
		maxCompleted = defaultMaxCompleted
	}
	return &Service{
		launcher:     launcher,
		now:          now,
		logger:       logger,
		onComplete:   opts.OnComplete,
		jobs:         make(map[string]Job),
		running:      make(map[string]struct{}),
		finished:     make(map[string]struct{}),
		maxCompleted: maxCompleted,
	}
}

// Start launches a job and returns as soon as the execution layer has accepted
// it. It never waits for the work itself.
func (s *Service) Start(ctx context.Context, req StartRequest) (Job, error) {
	operation := strings.TrimSpace(req.Operation)
	if operation == "" {
		return Job{}, ErrInvalidOperation
	}
	if s.launcher == nil {
		return Job{}, errNoLauncher
	}
	id, err := s.launcher.Start(ctx, StartRequest{
		Operation:   operation,
		SessionID:   req.SessionID,
		Channel:     req.Channel,
		Instruction: req.Instruction,
		Metadata:    cloneMetadata(req.Metadata),
	})
	if err != nil {
		return Job{}, err
	}
	if strings.TrimSpace(id) == "" {
		return Job{}, errors.New("async: launcher returned an empty job id")
	}
	job := Job{
		ID:        id,
		Operation: operation,
		SessionID: req.SessionID,
		Channel:   req.Channel,
		Metadata:  cloneMetadata(req.Metadata),
		Status:    StatusRunning,
		StartedAt: s.now(),
	}

	s.mu.Lock()
	// A fast job can report its completion before the id is recorded here. The
	// completion is the authoritative outcome, so it must not be overwritten
	// with "running"; the caller gets whatever the ledger holds.
	if _, exists := s.jobs[id]; exists {
		job = s.jobs[id]
	} else {
		s.jobs[id] = job
		s.running[id] = struct{}{}
	}
	s.mu.Unlock()
	return job, nil
}

// Stop asks the execution layer to cancel a job. An unknown id is an error; a
// job that already finished is a no-op (stopping twice is harmless).
func (s *Service) Stop(_ context.Context, jobID string) error {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return ErrUnknownJob
	}
	s.mu.Lock()
	job, known := s.jobs[jobID]
	s.mu.Unlock()
	if !known {
		return ErrUnknownJob
	}
	if job.Status != StatusRunning {
		return nil
	}
	if s.launcher == nil {
		return errNoLauncher
	}
	// Cancel can report false when the job finished in the meantime; that is not
	// a failure to stop it, so the error is deliberately ignored.
	s.launcher.Cancel(jobID)

	s.mu.Lock()
	defer s.mu.Unlock()
	// Re-read: the completion may have landed while Cancel was in flight, and
	// the authoritative outcome must win over the optimistic one.
	if current, ok := s.jobs[jobID]; ok && current.Status == StatusRunning {
		current.Status = StatusCanceled
		current.FinishedAt = s.now()
		s.jobs[jobID] = current
	}
	return nil
}

// Complete records one finished job and calls OnComplete exactly once. A
// completion for an unknown id is still delivered: a lost result is worse than
// a ledger entry without a matching start.
func (s *Service) Complete(c Completion) {
	status := c.Status
	if status == "" {
		status = StatusFailed
	}
	finishedAt := c.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = s.now()
	}

	s.mu.Lock()
	if _, done := s.finished[c.JobID]; done {
		s.mu.Unlock()
		s.logger.Warn("async completion ignored: job already finished", "job_id", c.JobID)
		return
	}
	job, known := s.jobs[c.JobID]
	job.ID = c.JobID
	if operation := strings.TrimSpace(c.Operation); operation != "" {
		job.Operation = operation
	}
	job.Status = status
	job.Output = c.Output
	job.Error = c.Error
	job.Attempts = c.Attempts
	if !c.StartedAt.IsZero() {
		job.StartedAt = c.StartedAt
	}
	job.FinishedAt = finishedAt
	s.jobs[c.JobID] = job
	delete(s.running, c.JobID)
	s.finished[c.JobID] = struct{}{}
	s.completedIDs = append(s.completedIDs, c.JobID)
	s.evictLocked()
	s.mu.Unlock()

	if !known {
		s.logger.Warn("async completion for an unknown job; delivering anyway", "job_id", c.JobID)
	}
	if s.onComplete != nil {
		c.Status = status
		c.FinishedAt = finishedAt
		s.onComplete(c)
	}
}

// Job returns a copy of one job.
func (s *Service) Job(id string) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return Job{}, false
	}
	job.Metadata = cloneMetadata(job.Metadata)
	return job, true
}

// evictLocked drops the oldest finished jobs beyond the ledger limit. Running
// jobs are never in completedIDs, so they are never evicted.
func (s *Service) evictLocked() {
	for len(s.completedIDs) > s.maxCompleted {
		oldest := s.completedIDs[0]
		s.completedIDs = s.completedIDs[1:]
		delete(s.jobs, oldest)
		delete(s.finished, oldest)
	}
}

// cloneMetadata copies a metadata map so callers cannot mutate the ledger.
func cloneMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return nil
	}
	cloned := make(map[string]string, len(metadata))
	for key, value := range metadata {
		cloned[key] = value
	}
	return cloned
}

// String makes a Status printable in logs and error messages.
func (s Status) String() string { return string(s) }
