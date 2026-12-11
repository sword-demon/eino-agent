package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	einoTool "github.com/cloudwego/eino/components/tool"

	"eino-agent/internal/async"
	"eino-agent/internal/router"
	"eino-agent/internal/worker"
)

// asyncCallbackChannel is the synthetic channel a finished async job reports on.
// The event also carries router.KindCallback: the channel name is the transport,
// the kind is what the router acts on.
const asyncCallbackChannel = "callback"

// asyncCallbackTimeout bounds one Handle call for a completion event. Dispatch
// is non-blocking, so this only guards a pathological decision path.
const asyncCallbackTimeout = 30 * time.Second

// asyncStack is the async execution layer of the event router: the ledger the
// model talks to (async.Service) and the launcher that turns a start request
// into a pool task.
//
// It exists because of a construction cycle: the async tools must be built
// before the worker runners (the runners own the tools), the launcher needs the
// pool, and the completion hook needs the router — while the pool's Sink needs
// the async service. Everything is created first and bound afterwards through
// bind, which mirrors the way the existing Sink binds the router through a
// variable.
type asyncStack struct {
	launcher *poolLauncher
	service  *async.Service
	logger   *slog.Logger

	mu      sync.Mutex
	router  *router.Router
	session SessionSink
}

// SessionSink persists an asynchronous result into the conversation that started
// the job. Implemented by the conversation service; nil means completions are
// only reported to the channel notifier.
type SessionSink interface {
	AppendNotice(ctx context.Context, sessionID, content string) error
}

// newAsyncStack builds the service and launcher without binding them to a pool
// or a router yet.
func newAsyncStack(logger *slog.Logger) *asyncStack {
	if logger == nil {
		logger = slog.Default()
	}
	stack := &asyncStack{logger: logger}
	stack.launcher = &poolLauncher{logger: logger, owns: make(map[string]struct{})}
	stack.service = async.New(stack.launcher, async.Options{
		Logger:     logger,
		OnComplete: stack.onJobComplete,
	})
	return stack
}

// tools returns the model-facing async_start / async_stop tools. They are
// handed to the workers only: the router keeps its zero-tool property.
func (s *asyncStack) tools() ([]einoTool.BaseTool, error) {
	return async.NewTools(s.service)
}

// bind wires the execution layer to the pool and the router. Both already exist
// by the time this is called; no task can be dispatched before the wiring
// finishes, because the gateway is only reachable after assembleRouter returns.
func (s *asyncStack) bind(pool *worker.Pool, rt *router.Router) {
	s.launcher.bind(pool)
	s.mu.Lock()
	s.router = rt
	s.mu.Unlock()
}

// bindSession attaches the conversation writer used to deliver a job result into
// the session that asked for it.
func (s *asyncStack) bindSession(sink SessionSink) {
	s.mu.Lock()
	s.session = sink
	s.mu.Unlock()
}

// Job is the read side used by tests and by future status endpoints.
func (s *asyncStack) Job(id string) (async.Job, bool) { return s.service.Job(id) }

// complete is the worker-Sink half: a finished task that was started as an
// async job becomes a Completion.
//
// Tasks the router dispatched itself are deliberately ignored here. Their
// result already goes to rt.OnTaskResult, and turning it into a callback event
// would start another task whose result would start another — an endless loop.
// Only jobs started through async_start re-enter the router as events.
func (s *asyncStack) complete(result worker.Result) {
	if !s.launcher.ownsJob(result.TaskID) {
		return
	}
	s.launcher.release(result.TaskID)
	s.service.Complete(async.Completion{
		JobID:      result.TaskID,
		Operation:  result.Kind,
		Status:     asyncStatus(result.Status),
		Output:     result.Output,
		Error:      result.Error,
		Attempts:   result.Attempts,
		StartedAt:  result.StartedAt,
		FinishedAt: result.FinishedAt,
	})
}

// onJobComplete turns one finished job into a router event, which is what makes
// the loop full duplex: the answer arrives as a new input the ReAct loop
// consumes, instead of as a tool result the caller had to wait for.
func (s *asyncStack) onJobComplete(c async.Completion) {
	s.mu.Lock()
	rt := s.router
	s.mu.Unlock()
	if rt == nil {
		s.logger.Warn("async completion arrived before the router was bound", "job_id", c.JobID)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), asyncCallbackTimeout)
	defer cancel()

	// Both destinations are legitimate and they are not alternatives: the
	// session is where the requester reads the answer, the channel is where the
	// request came from. Only one of them may be configured.
	s.deliverToSession(ctx, c)

	event := s.callbackEvent(c)
	// Queue the decision instead of running it here. This call happens inside the
	// worker pool's result sink, before the pool decrements its pending count, so
	// anything slow here delays shutdown — the intake keeps it to an enqueue.
	if intake := rt.Intake(); intake != nil {
		if _, err := intake.Submit(event); err != nil {
			s.logger.Warn("async completion could not be queued",
				"job_id", c.JobID, "error", err)
		}
		return
	}
	// No intake configured (a deployment without the queue): the legacy inline
	// path, which is bounded by asyncCallbackTimeout.
	if _, err := rt.Handle(ctx, event); err != nil {
		s.logger.Warn("async callback event was not accepted", "job_id", c.JobID, "error", err)
	}
}

// deliverToSession appends the finished job to its conversation so the next
// turn's ReAct loop reads it as history.
func (s *asyncStack) deliverToSession(ctx context.Context, c async.Completion) {
	s.mu.Lock()
	sink := s.session
	s.mu.Unlock()
	if sink == nil {
		return
	}
	job, ok := s.service.Job(c.JobID)
	if !ok || strings.TrimSpace(job.SessionID) == "" {
		return
	}
	text := firstNonBlank(c.Output, c.Error)
	if c.Status != async.StatusDone {
		text = firstNonBlank(c.Error, c.Output)
	}
	notice := "后台作业 " + c.Operation + " " + string(c.Status)
	if text != "" {
		notice += "：" + text
	}
	if err := sink.AppendNotice(ctx, job.SessionID, notice); err != nil {
		s.logger.Warn("append async result to session failed",
			"job_id", c.JobID, "session_id", job.SessionID, "error", err)
	}
}

// callbackEvent renders a completion as an inbound event.
func (s *asyncStack) callbackEvent(c async.Completion) router.ChannelEvent {
	metadata := map[string]string{
		// The marker the router needs to keep a callback out of task dispatch.
		// Without it a completion would be decided like any other message and
		// could start the next job, which is the recursion this loop must not
		// have. Routing policy lives in internal/router; this layer only labels
		// the event.
		"async_callback": "1",
		"job_id":         c.JobID,
		"status":         string(c.Status),
	}
	// Kind is set on the event itself; the metadata copy is the fallback for a
	// router that classifies from metadata before normalising (Classify reads
	// Metadata["kind"] first).
	metadata["kind"] = string(router.KindCallback)
	if c.Operation != "" {
		metadata["operation"] = c.Operation
	}
	if job, ok := s.service.Job(c.JobID); ok {
		if job.SessionID != "" {
			metadata["session_id"] = job.SessionID
		}
		if job.Channel != "" {
			metadata["origin_channel"] = job.Channel
		}
	}

	// The body is what the operator reads. For a failed job the error is the
	// answer; a partial output is context at best, and presenting it as the
	// failure reason hides the real cause (a 401, a quota, a timeout).
	body := strings.TrimSpace(c.Output)
	switch c.Status {
	case async.StatusFailed, async.StatusCanceled:
		body = firstNonBlank(c.Error, c.Output)
	default:
		body = firstNonBlank(c.Output, c.Error)
	}
	return router.ChannelEvent{
		ID:       "callback:" + c.JobID,
		Channel:  asyncCallbackChannel,
		Kind:     router.KindCallback,
		Actor:    c.Operation,
		Subject:  "async job finished: " + string(c.Status),
		Body:     body,
		Metadata: metadata,
	}
}

// firstNonBlank returns the first value with non-space content.
func firstNonBlank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// asyncStatus maps a worker status onto the async vocabulary. "ok" is the only
// name that differs; the worker reports execution success, the ledger reports a
// job that produced its answer.
func asyncStatus(status string) async.Status {
	switch status {
	case worker.StatusOK:
		return async.StatusDone
	case worker.StatusCanceled:
		return async.StatusCanceled
	default:
		return async.StatusFailed
	}
}

// poolLauncher implements async.Launcher over the worker pool.
//
// It owns the job ids: the id is minted here and registered before the task is
// queued, so the pool's Sink can tell a model-started job from a task the
// router dispatched without depending on map timing.
type poolLauncher struct {
	logger *slog.Logger

	mu   sync.Mutex
	pool *worker.Pool
	owns map[string]struct{}
	seq  atomic.Uint64
}

// bind attaches the pool. Called once, from asyncStack.bind.
func (l *poolLauncher) bind(pool *worker.Pool) {
	l.mu.Lock()
	l.pool = pool
	l.mu.Unlock()
}

// Start implements async.Launcher. An unknown operation surfaces as
// worker.ErrUnknownKind, which the tool maps to a 400 the model can act on.
func (l *poolLauncher) Start(ctx context.Context, req async.StartRequest) (string, error) {
	l.mu.Lock()
	pool := l.pool
	l.mu.Unlock()
	if pool == nil {
		return "", fmt.Errorf("async: launcher is not bound to a worker pool")
	}

	id := fmt.Sprintf("job-%d-%d", time.Now().UnixNano(), l.seq.Add(1))
	l.register(id)
	_, err := pool.Dispatch(ctx, worker.Task{
		ID:          id,
		Kind:        req.Operation,
		Instruction: req.Instruction,
		Channel:     req.Channel,
		EventID:     "job:" + id,
		Metadata:    jobMetadata(id, req),
	})
	if err != nil {
		// Nothing was queued, so no result will ever arrive; drop the ownership
		// claim instead of leaking it.
		l.release(id)
		return "", err
	}
	return id, nil
}

// Cancel implements async.Launcher.
func (l *poolLauncher) Cancel(id string) bool {
	l.mu.Lock()
	pool := l.pool
	l.mu.Unlock()
	if pool == nil {
		return false
	}
	return pool.Cancel(id)
}

// isAsyncJob reports whether a task id belongs to a model-started async job.
// Those results close the ledger and re-enter the router as a callback event, so
// they must not also be recorded as a task result: they were never in the
// router's in-flight set, and they would crowd the recent-results window.
func (s *asyncStack) isAsyncJob(taskID string) bool {
	return s.launcher.ownsJob(taskID)
}

// ownsJob reports whether id was started through this launcher.
func (l *poolLauncher) ownsJob(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.owns[id]
	return ok
}

// register claims an id before it is queued, which is what makes the ownership
// check race-free against a task that finishes instantly.
func (l *poolLauncher) register(id string) {
	l.mu.Lock()
	l.owns[id] = struct{}{}
	l.mu.Unlock()
}

// release drops one claim once its completion has been recorded.
func (l *poolLauncher) release(id string) {
	l.mu.Lock()
	delete(l.owns, id)
	l.mu.Unlock()
}

// jobMetadata carries the identity the worker needs to describe the work, plus
// the session so a completion can be reported back to its origin.
func jobMetadata(id string, req async.StartRequest) map[string]string {
	metadata := make(map[string]string, len(req.Metadata)+3)
	for key, value := range req.Metadata {
		metadata[key] = value
	}
	metadata["job_id"] = id
	metadata["async_job"] = "1"
	if req.SessionID != "" {
		metadata["session_id"] = req.SessionID
	}
	if req.Channel != "" {
		metadata["origin_channel"] = req.Channel
	}
	return metadata
}
