package router

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// RouterAgent decides which tasks one event implies. It receives the shared
// context snapshot plus the event and returns tasks; it never executes
// anything itself.
//
// The interface exists so a model-backed implementation can be added later
// without touching Router. Any such implementation must be built from
// RouterToolSpec() and validated with ValidateRouterTools before use.
type RouterAgent interface {
	Decide(ctx context.Context, snapshot string, ev ChannelEvent) ([]Task, error)
}

// Task kinds the rule agent can produce. They match the runners the server
// registers, so a rule decision is always dispatchable.
const (
	KindRepro  = "repro"
	KindReview = "review"
)

// Task priority used by the rule agent. A fixed mid value keeps the field
// meaningful without pretending the rules can rank importance.
const ruleTaskPriority = 5

// RuleRouterAgent is the default, dependency-free decision maker: it maps an
// event to a task kind by channel and by keywords in the subject/body. It is
// deliberately dumb and predictable — a wrong rule is easy to read and to fix,
// and the router keeps working with no model configured at all.
type RuleRouterAgent struct{}

// Decide implements RouterAgent.
func (RuleRouterAgent) Decide(_ context.Context, _ string, ev ChannelEvent) ([]Task, error) {
	kind := ruleKind(ev)
	instruction := buildInstruction(ev)
	metadata := map[string]string{
		"channel":   ev.Channel,
		"event_id":  ev.ID,
		"actor":     ev.Actor,
		"source_id": ev.SourceID,
	}
	for key, value := range ev.Metadata {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	return []Task{{
		Kind:        kind,
		Instruction: instruction,
		Priority:    ruleTaskPriority,
		Metadata:    metadata,
	}}, nil
}

// ruleKind picks the task kind: a code-review request goes to review, anything
// that reads like a failure report goes to repro, and the channel supplies the
// default when no keyword matches.
func ruleKind(ev ChannelEvent) string {
	text := strings.ToLower(strings.TrimSpace(ev.Subject + " " + ev.Body))
	if containsAny(text, "review", "audit", "审查", "评审", "代码检查") {
		return KindReview
	}
	if containsAny(text, "bug", "error", "fail", "crash", "panic", "repro", "失败", "报错", "复现", "异常") {
		return KindRepro
	}
	switch ev.Channel {
	case "github":
		// A GitHub delivery is normally a change to look at.
		return KindReview
	default:
		return KindRepro
	}
}

// containsAny reports whether text contains any keyword.
func containsAny(text string, keywords ...string) bool {
	for _, keyword := range keywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

// buildInstruction turns an event into the worker's task prompt. The worker is
// a full agent, so the instruction carries the raw material instead of a
// half-finished plan.
func buildInstruction(ev ChannelEvent) string {
	var b strings.Builder
	b.WriteString("Handle the following inbound event.\n")
	b.WriteString("Channel: " + ev.Channel + "\n")
	if ev.Actor != "" {
		b.WriteString("From: " + ev.Actor + "\n")
	}
	if ev.Subject != "" {
		b.WriteString("Subject: " + ev.Subject + "\n")
	}
	if ev.Body != "" {
		b.WriteString("Body:\n" + ev.Body + "\n")
	}
	return b.String()
}

// RouterOptions configures a Router. Only Dispatcher is required in practice;
// everything else has a working default.
type RouterOptions struct {
	// Channels are the inbound channels the gateway can serve. Duplicate names
	// keep the last one.
	Channels []Channel
	// Context is the shared working memory. Nil builds a default one.
	Context *SharedContext
	// Dispatcher hands tasks to the worker layer. Nil disables dispatching
	// (decisions are still recorded), which is useful in tests only.
	Dispatcher Dispatcher
	// Agent decides tasks. Nil selects RuleRouterAgent.
	Agent RouterAgent
	// RouterTools names the tools the router-side decision agent is (or will
	// be) built with. New validates them: a toolset containing an execution
	// tool is refused and the router falls back to rules. This is what makes
	// the allowlist in tools.go load-bearing instead of documentation — a
	// mis-wired router can lose its model, never gain a shell.
	RouterTools []string
	// Notifier receives a short message per finished task. Nil disables it.
	Notifier Notifier
	// Logger receives operational warnings. Nil falls back to slog.Default().
	Logger *slog.Logger
	// Now is injectable for tests.
	Now func() time.Time
}

// notifyTimeout bounds one notification call so a slow channel cannot pin the
// goroutine that processes task results.
const notifyTimeout = 10 * time.Second

// Router receives channel events, keeps the shared context, and dispatches
// task decisions. It never executes work itself.
type Router struct {
	channels   map[string]Channel
	shared     *SharedContext
	dispatcher Dispatcher
	agent      RouterAgent
	notifier   Notifier
	logger     *slog.Logger
	now        func() time.Time
	// idSeq makes router-assigned task ids unique within the process.
	idSeq atomic.Uint64
}

// New builds a router. It never returns nil: missing optional pieces fall back
// to documented defaults.
func New(opts RouterOptions) *Router {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	shared := opts.Context
	if shared == nil {
		shared = NewSharedContext()
	}
	agent := opts.Agent
	if len(opts.RouterTools) > 0 {
		if err := ValidateRouterTools(opts.RouterTools); err != nil {
			// Fail closed: an invalid router toolset must not reach a model.
			logger.Error("router toolset rejected; falling back to rule-based dispatch", "error", err)
			agent = nil
		}
	}
	if agent == nil {
		agent = RuleRouterAgent{}
	}
	channels := make(map[string]Channel, len(opts.Channels))
	for _, channel := range opts.Channels {
		if channel == nil {
			continue
		}
		channels[channel.Name()] = channel
	}
	return &Router{
		channels:   channels,
		shared:     shared,
		dispatcher: opts.Dispatcher,
		agent:      agent,
		notifier:   opts.Notifier,
		logger:     logger,
		now:        now,
	}
}

// Context exposes the shared working memory (the gateway and the wiring need it
// for status reporting).
func (r *Router) Context() *SharedContext { return r.shared }

// Handle deduplicates, records and dispatches one event. It returns as soon as
// the tasks are queued: it never waits for a task to finish.
func (r *Router) Handle(ctx context.Context, ev ChannelEvent) (Handled, error) {
	ev = normalizeEvent(ev, r.now())

	// Dedupe before recording: a redelivery must not appear twice in the
	// shared context, otherwise the snapshot a decision reads double-counts it.
	if r.shared.IsDuplicate(ev.ID) {
		return Handled{Duplicate: true}, nil
	}
	r.shared.RecordEvent(ev)

	tasks, err := r.agent.Decide(ctx, r.shared.Snapshot(), ev)
	if err != nil {
		// Nothing was dispatched, so release the dedupe entry: the sender's
		// retry of this delivery must not be answered as a duplicate.
		r.shared.Forget(ev.ID)
		return Handled{}, err
	}

	handled := Handled{TaskIDs: make([]string, 0, len(tasks))}
	if r.dispatcher == nil {
		// Degraded mode (tests, or a deployment without a pool): the decision
		// is visible in the context but nothing runs.
		r.logger.Warn("router has no dispatcher; task decisions were not dispatched", "event_id", ev.ID)
		return handled, nil
	}

	var firstErr error
	skipped := 0
	for _, task := range tasks {
		if strings.TrimSpace(task.Kind) == "" {
			r.logger.Warn("router decision produced a task without a kind", "event_id", ev.ID)
			skipped++
			continue
		}
		// The channel and event id come from the event, not the decision: a
		// decision model must not be able to redirect a result elsewhere.
		task.Channel = ev.Channel
		task.EventID = ev.ID
		if task.Metadata == nil {
			task.Metadata = map[string]string{}
		}
		// The router always assigns the id and records the task as in flight
		// *before* dispatching. A fast task (a runner that fails immediately on
		// a bad credential, say) can report its result before Dispatch returns;
		// if the registration came afterwards it would resurrect a finished
		// task as permanently in flight. A decision-supplied id is discarded:
		// two events sharing one id would collide in the shared context.
		task.ID = r.newTaskID()
		r.shared.StartTask(task)

		id, dispatchErr := r.dispatcher.Dispatch(ctx, task)
		if dispatchErr == nil && id != task.ID {
			// The router recorded task.ID as in flight; a different id would
			// leave that entry to never be resolved and lose the result's
			// correlation. Dispatchers must keep a caller-supplied id.
			r.shared.AbandonTask(task.ID)
			dispatchErr = fmt.Errorf("%w: dispatcher returned id %q for task %q",
				ErrInvalidTask, id, task.ID)
		}
		if dispatchErr != nil {
			// Nothing will ever report on this id, so drop the in-flight entry
			// instead of leaving a phantom task behind.
			r.shared.AbandonTask(task.ID)
			r.logger.Warn("dispatch failed",
				"event_id", ev.ID, "kind", task.Kind, "error", dispatchErr)
			if firstErr == nil {
				firstErr = dispatchErr
			}
			continue
		}
		handled.TaskIDs = append(handled.TaskIDs, id)
	}

	// Surface an error when nothing at all could be queued: a partial dispatch
	// already produced work, and reporting failure would invite a duplicate
	// retry.
	if len(tasks) > 0 && len(handled.TaskIDs) == 0 {
		// This delivery produced no work, so the dedupe entry must go too: the
		// sender is about to retry the same event id, and swallowing that retry
		// as a duplicate would lose the task permanently.
		r.shared.Forget(ev.ID)
		if firstErr != nil {
			return Handled{}, firstErr
		}
		return Handled{}, fmt.Errorf("%w: decision produced %d task(s) without a kind",
			ErrInvalidTask, skipped)
	}
	return handled, nil
}

// newTaskID builds a process-unique task id. The router, not the worker, owns
// the id so it can record the task before the worker might report on it.
func (r *Router) newTaskID() string {
	return fmt.Sprintf("task-%d-%d", r.now().UnixNano(), r.idSeq.Add(1))
}

// OnTaskResult records a finished task and notifies its channel. It is meant to
// be called from the worker's result sink.
func (r *Router) OnTaskResult(result Result) {
	task := r.shared.FinishTask(result)

	if r.notifier == nil {
		return
	}
	channel := strings.TrimSpace(task.Channel)
	if channel == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	if err := r.notifier.Notify(ctx, channel, formatNotification(result)); err != nil {
		r.logger.Warn("notify task result failed",
			"task_id", result.TaskID, "channel", channel, "error", err)
	}
}

// formatNotification renders the one-line message sent back to a channel.
func formatNotification(result Result) string {
	summary := firstNonEmpty(result.Error, result.Output)
	if summary == "" {
		summary = "no output"
	}
	return "task " + result.TaskID + " (" + result.Kind + ") " + result.Status + ": " + truncate(singleLine(summary), 500)
}

// Handler returns the webhook gateway: POST /api/events/{channel}.
func (r *Router) Handler() http.Handler { return http.HandlerFunc(r.serveEvent) }
