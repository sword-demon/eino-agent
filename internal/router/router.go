package router

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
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
	// KindReproLite is the cheap reproduction pass: a small iteration budget and
	// no scout sub-agents. The cascade routes strongly evidenced reports here, and
	// only weak ones to KindRepro — that is what makes the direct route cheaper
	// rather than merely labelled differently.
	KindReproLite = "repro_lite"
)

// Task priority used by the rule agent. A fixed mid value keeps the field
// meaningful without pretending the rules can rank importance.
const ruleTaskPriority = 5

// RuleRouterAgent is the default, dependency-free decision maker: it maps an
// event to a task kind by channel and by keywords in the subject/body. It is
// deliberately dumb and predictable — a wrong rule is easy to read and to fix,
// and the router keeps working with no model configured at all.
type RuleRouterAgent struct {
	// MentionNames are the handles that address this agent. When they are
	// configured, stage 2 can finally say "not for us": an admitted chat message
	// that neither names the agent nor asks for anything is not worth a task.
	// Empty means the operator has not told the router how it is addressed, so
	// stage 2 stays permissive rather than guessing.
	MentionNames []string
}

// Decide implements RouterAgent. Stage 2 is where an admitted event is turned
// into (or denied) work: it picks the task kind, its priority, and whether the
// event is worth a task at all. An event that passes stage 1 can still end here
// with no task — that is the "not worth dispatching" answer, and it is a success
// rather than an error.
func (a RuleRouterAgent) Decide(_ context.Context, _ string, ev ChannelEvent) ([]Task, error) {
	kind, priority, worth := a.planFor(ev)
	if !worth {
		return nil, nil
	}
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
		Priority:    priority,
		Metadata:    metadata,
	}}, nil
}

// planFor is the second stage's decision: what to do, how urgent it is, and
// whether to do anything at all. Kind is preferred over keywords because it was
// derived from structure (a GitHub event name, a callback) rather than a guess
// about the text.
func (a RuleRouterAgent) planFor(ev ChannelEvent) (kind string, priority int, worth bool) {
	switch ev.Kind {
	case KindCallback:
		// Delivered by Router.Handle, never dispatched: dispatching would start
		// a job whose completion is another callback, forever.
		return "", 0, false
	case KindDeploy:
		// A failed rollout is the most urgent thing the system can see.
		return KindRepro, 9, true
	case KindCI:
		return KindRepro, 8, true
	}

	text := strings.ToLower(strings.TrimSpace(ev.Subject + " " + ev.Body))
	// A pull request or issue is a review by its structure. Keywords must not
	// downgrade it to a reproduction: "panic" inside a diff is the thing being
	// reviewed, not a defect report about the service.
	if ev.Kind == KindIssue {
		return KindReview, 5, true
	}
	switch {
	case containsAny(text, reviewSignals...):
		return KindReview, 6, true
	case containsAny(text, "bug", "error", "fail", "crash", "panic", "repro", "失败", "报错", "复现", "异常"):
		return KindRepro, 7, true
	}
	if strings.EqualFold(strings.TrimSpace(ev.Channel), "github") {
		// A GitHub delivery is normally a change to look at.
		return KindReview, 5, true
	}
	if ev.Kind != KindChat && ev.Kind != KindEmail && ev.Kind != KindUnknown {
		return KindRepro, ruleTaskPriority, true
	}
	// A conversational event with no wording signal: it is work only if it
	// addresses the agent. This is the one place stage 2 can genuinely refuse,
	// and it only refuses when the operator has told us how to be addressed.
	if len(a.MentionNames) == 0 {
		return KindRepro, ruleTaskPriority, true
	}
	if !(RuleFilter{MentionNames: a.MentionNames}).mentioned(ev) {
		return "", 0, false
	}
	return KindRepro, ruleTaskPriority, true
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
	// Filter is the rule-based first-stage screen. Nil admits every event (the
	// router then decides on all of them). A filter error fails open: an event is
	// never dropped because the screen itself broke.
	Filter Filter
	// Triage is the model-backed first-stage screen. When set and the budget
	// allows it, it runs before Filter; otherwise Filter is the screen. A triage
	// error falls back to Filter rather than admitting everything.
	Triage Triage
	// Dedupe configures the two cheap duplicate layers (byte fingerprint and
	// filtered verdict) and the optional semantic layer.
	Dedupe DedupeOptions
	// Budget is the triage budget breaker. Nil means the triage is unlimited.
	Budget *Budget
	// Formatter renders a result for the channel it is sent to. Nil uses
	// AdaptiveFormatter.
	Formatter Formatter
	// EvidenceGate checks that a defect report carries something reproducible
	// before a worker is paid to try. Nil disables the gate.
	EvidenceGate EvidenceGate
	// Classifier scores reproducibility after the gate passed. Nil treats every
	// gated report as directly reproducible.
	Classifier ReproducibilityClassifier
	// Cache is the semantic result cache consulted before any decision. Nil
	// disables it. Cache results only when Embedder is also set.
	Cache *SemanticCache
	// Embedder produces the vectors the cache compares. Required by Cache.
	Embedder Embedder
	// ModelVersion identifies the worker model, so a cached answer produced by
	// another model is never reused.
	ModelVersion string
	// PermissionVersion identifies the permission scope of the caller. It is a
	// function because one deployment serves several scopes. Nil means the
	// router uses Metadata["permission_version"] on the event, then
	// Metadata["user_id"], then the empty scope.
	PermissionVersion func(ChannelEvent) string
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
	channels          map[string]Channel
	shared            *SharedContext
	dispatcher        Dispatcher
	agent             RouterAgent
	notifier          Notifier
	filter            Filter
	triage            Triage
	dedupe            *dedupeLayers
	budget            *Budget
	formatter         Formatter
	evidence          EvidenceGate
	classifier        ReproducibilityClassifier
	cache             *SemanticCache
	embedder          Embedder
	modelVersion      string
	permissionVersion func(ChannelEvent) string
	logger            *slog.Logger
	now               func() time.Time
	// idSeq makes router-assigned task ids unique within the process.
	idSeq atomic.Uint64
	// Cost-control counters. They are atomics rather than a map so reading stats
	// never contends with the dispatch path.
	stats routerStats
	// intake, when set, makes the gateway asynchronous: events are queued and the
	// caller polls a job instead of waiting for the decision.
	intake *Intake
	// pendingCandidates remembers what text and vector produced each in-flight
	// task, so its result can be stored into the cache when it comes back.
	candidatesMu      sync.Mutex
	pendingCandidates map[string]cacheCandidate
}

// cacheCandidate is the input half of a cache entry, kept until the task result
// arrives.
type cacheCandidate struct {
	text              string
	vector            []float64
	permissionVersion string
}

// routerStats is a snapshot-able set of cost-control counters.
type routerStats struct {
	gateRejected     atomic.Uint64
	cascadeDirect    atomic.Uint64
	cascadeEscalated atomic.Uint64
	cacheHits        atomic.Uint64
	cacheMisses      atomic.Uint64
	dedupedTransport atomic.Uint64
	dedupedFiltered  atomic.Uint64
	dedupedSemantic  atomic.Uint64
	budgetShed       atomic.Uint64
}

// Stats is the cost-control counter snapshot. The escalation ratio is the
// number an operator watches: it is the share of gated reports that still paid
// for the expensive path.
type Stats struct {
	GateRejected     uint64
	CascadeDirect    uint64
	CascadeEscalated uint64
	CacheHits        uint64
	CacheMisses      uint64
	// Duplicate layers: how many model calls each one avoided.
	DedupedTransport uint64
	DedupedFiltered  uint64
	DedupedSemantic  uint64
	BudgetShed       uint64
}

// EscalationRatio is escalated / (direct + escalated); 0 when nothing was routed.
func (s Stats) EscalationRatio() float64 {
	total := s.CascadeDirect + s.CascadeEscalated
	if total == 0 {
		return 0
	}
	return float64(s.CascadeEscalated) / float64(total)
}

// Cache exposes the semantic cache for status reporting and tests. It is nil
// when the cache is disabled.
func (r *Router) Cache() *SemanticCache { return r.cache }

// Stats returns the current counters.
func (r *Router) Stats() Stats {
	return Stats{
		GateRejected:     r.stats.gateRejected.Load(),
		CascadeDirect:    r.stats.cascadeDirect.Load(),
		CascadeEscalated: r.stats.cascadeEscalated.Load(),
		CacheHits:        r.stats.cacheHits.Load(),
		CacheMisses:      r.stats.cacheMisses.Load(),
		DedupedTransport: r.stats.dedupedTransport.Load(),
		DedupedFiltered:  r.stats.dedupedFiltered.Load(),
		DedupedSemantic:  r.stats.dedupedSemantic.Load(),
		BudgetShed:       r.stats.budgetShed.Load(),
	}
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
	formatter := opts.Formatter
	if formatter == nil {
		formatter = AdaptiveFormatter{}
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
		channels:          channels,
		shared:            shared,
		dispatcher:        opts.Dispatcher,
		agent:             agent,
		notifier:          opts.Notifier,
		filter:            opts.Filter,
		triage:            opts.Triage,
		dedupe:            newDedupeLayers(opts.Dedupe),
		budget:            opts.Budget,
		formatter:         formatter,
		evidence:          opts.EvidenceGate,
		classifier:        opts.Classifier,
		cache:             opts.Cache,
		embedder:          opts.Embedder,
		modelVersion:      opts.ModelVersion,
		permissionVersion: opts.PermissionVersion,
		pendingCandidates: make(map[string]cacheCandidate),
		logger:            logger,
		now:               now,
	}
}

// Context exposes the shared working memory (the gateway and the wiring need it
// for status reporting).
func (r *Router) Context() *SharedContext { return r.shared }

// Handle deduplicates, records and dispatches one event. It returns as soon as
// the tasks are queued: it never waits for a task to finish.
func (r *Router) Handle(ctx context.Context, ev ChannelEvent) (Handled, error) {
	ev = normalizeEvent(ev, r.now())

	// Cost layers, cheapest first. Nothing below this point runs for an event one
	// of them has already answered, which is the whole purpose: every layer here
	// is orders of magnitude cheaper than the model call it removes.
	report := r.screenCheap(ctx, ev)
	if report.DuplicateLayer != "" {
		return r.shortCircuit(ev, report)
	}

	// Stage 1: screen noise out before it costs a decision, a dedupe slot or a
	// line in the shared context. A broken screen fails open — dropping events
	// because the filter errored would be worse than deciding on noise.
	verdict, filterErr := r.screen(ctx, ev, report.Mode)
	if filterErr != nil {
		r.logger.Warn("event screen failed; admitting the event",
			"event_id", ev.ID, "mode", string(report.Mode), "error", filterErr)
	} else if !verdict.Relevant {
		// L2: remember the verdict. A provider retrying the same delivery must not
		// pay for the same triage again, even long after the transport window.
		if r.dedupe != nil {
			r.dedupe.filtered.remember(report.Fingerprint)
		}
		r.rememberSemantic(report, true)
		return Handled{Filtered: true, FilterReason: verdict.Reason}, nil
	} else {
		if ev.Kind == "" || ev.Kind == KindUnknown {
			ev.Kind = verdict.Kind
		}
		r.logger.Debug("event admitted",
			"event_id", ev.ID, "kind", verdict.Kind, "mode", string(report.Mode),
			"score", verdict.Score, "reason", verdict.Reason)
	}
	// The byte fingerprint is recorded only once the event produced work (or was
	// deliberately filtered). Recording it earlier would make a failed dispatch
	// unretryable: the provider's retry would look like a duplicate of something
	// that never ran.
	pendingFingerprint := report.Fingerprint

	// Dedupe before recording: a redelivery must not appear twice in the
	// shared context, otherwise the snapshot a decision reads double-counts it.
	if r.shared.IsDuplicate(ev.ID) {
		return Handled{Duplicate: true}, nil
	}
	r.shared.RecordEvent(ev)

	// Stage 2, special case: an async completion is already the answer to work
	// this system accepted. Dispatching a task for it would start another job
	// that completes into another callback — an unbounded loop of paid model
	// runs. It is delivered to its origin channel instead.
	if ev.Kind == KindCallback {
		r.deliverCallback(ev)
		return Handled{}, nil
	}

	// Evidence gate, evaluated before anything that could cost money. It runs
	// here rather than at dispatch time so a report that will be refused never
	// reaches the cache's embedding call either: the refusal path must be free.
	var evidence EvidenceVerdict
	gated := false
	if r.evidence != nil && shouldGateForEvidence(ev) {
		verdict, gateErr := r.evidence.Check(ctx, ev)
		if gateErr != nil {
			// Fail open: a broken gate must not become a way to lose reports.
			r.logger.Warn("evidence gate failed; admitting the event", "event_id", ev.ID, "error", gateErr)
		} else if !verdict.Sufficient {
			r.stats.gateRejected.Add(1)
			r.replyClarification(ev, verdict.Reason)
			r.logger.Info("evidence gate rejected a report",
				"event_id", ev.ID, "reason", verdict.Reason)
			return Handled{Clarification: ClarificationTemplate}, nil
		} else {
			evidence, gated = verdict, true
		}
	}

	// Semantic cache: a paraphrase of a report already handled is answered from
	// the stored result. This sits before the decision on purpose — a
	// model-backed decision would otherwise be paid for on every rephrasing,
	// which is exactly the cost this layer exists to remove.
	cached, hit, cacheVector := r.checkCache(ctx, ev)
	if hit {
		r.stats.cacheHits.Add(1)
		r.deliverCachedResult(ev, cached)
		r.logger.Info("semantic cache hit",
			"event_id", ev.ID, "task_id", cached.TaskID, "kind", cached.Kind)
		return Handled{CacheHit: true}, nil
	}
	if r.cache != nil {
		r.stats.cacheMisses.Add(1)
	}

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
		if r.dedupe != nil {
			r.dedupe.bytes.remember(pendingFingerprint)
		}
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
		// Cascade: a gated report is routed by reproducibility. Reports that were
		// not gated (review requests, non-defect traffic) keep the plain path.
		if gated && strings.EqualFold(strings.TrimSpace(task.Kind), KindRepro) {
			r.routeCascade(ctx, ev, &task, evidence)
		}

		// The router always assigns the id and records the task as in flight
		// *before* dispatching. A fast task (a runner that fails immediately on
		// a bad credential, say) can report its result before Dispatch returns;
		// if the registration came afterwards it would resurrect a finished
		// task as permanently in flight. A decision-supplied id is discarded:
		// two events sharing one id would collide in the shared context.
		task.ID = r.newTaskID()
		r.shared.StartTask(task)

		r.rememberCandidate(task.ID, ev, cacheVector)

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
			// and the cache candidate instead of leaking both.
			r.shared.AbandonTask(task.ID)
			r.dropCandidate(task.ID)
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

	// The event produced work: now it is a transport duplicate for the next
	// delivery of the same bytes, and the semantic layer knows it was accepted.
	if r.dedupe != nil {
		r.dedupe.bytes.remember(pendingFingerprint)
	}
	r.rememberSemantic(report, false)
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

	// A lite pass that could not finish must hand over to the full worker rather
	// than stand as the answer: its output is a request for more capacity, not a
	// result. This is the only escalation the result path performs, and it is
	// bounded to one hop by the escalated_from marker.
	if maybeEscalated := r.escalateLiteResult(task, result); !maybeEscalated {
		// A successful result is an answer worth reusing; a failure is not,
		// because serving a cached failure would deny a later attempt that might
		// succeed. An inconclusive lite result is not cached either — caching it
		// would make the half-answer permanent.
		r.storeResult(result)
	}

	if r.notifier == nil {
		return
	}
	channel := strings.TrimSpace(task.Channel)
	if channel == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()

	// Output shape is the channel's business: a chat thread wants a nudge, a
	// pull request or a mailbox wants the full hand-off.
	text, formatErr := r.formatter.Format(ctx, channel, result)
	if formatErr != nil {
		r.logger.Warn("format task result failed; sending the plain summary",
			"task_id", result.TaskID, "channel", channel, "error", formatErr)
		text = formatNotification(result)
	}
	if err := r.notifier.Notify(ctx, channel, text); err != nil {
		r.logger.Warn("notify task result failed",
			"task_id", result.TaskID, "channel", channel, "error", err)
	}
}

// deliverCallback ships a finished async job to the channel that asked for it.
// The event body carries the job output; the metadata carries what the router
// needs to rebuild a Result for the formatter.
func (r *Router) deliverCallback(ev ChannelEvent) {
	if r.notifier == nil {
		return
	}
	channel := strings.TrimSpace(firstNonEmpty(
		ev.Metadata["origin_channel"], ev.Metadata["channel"]))
	if channel == "" {
		r.logger.Warn("async completion has no origin channel", "event_id", ev.ID)
		return
	}
	result := Result{
		TaskID: strings.TrimSpace(ev.Metadata["job_id"]),
		Kind:   strings.TrimSpace(ev.Metadata["operation"]),
		Status: callbackStatus(ev.Metadata["status"]),
	}
	if result.TaskID == "" {
		result.TaskID = ev.ID
	}
	if result.Status == StatusOK {
		result.Output = ev.Body
	} else {
		result.Error = firstNonEmpty(ev.Body, ev.Subject)
	}

	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	text, err := r.formatter.Format(ctx, channel, result)
	if err != nil {
		r.logger.Warn("format async completion failed; sending the plain summary",
			"event_id", ev.ID, "channel", channel, "error", err)
		text = formatNotification(result)
	}
	if err := r.notifier.Notify(ctx, channel, text); err != nil {
		r.logger.Warn("notify async completion failed", "event_id", ev.ID, "channel", channel, "error", err)
	}
}

// callbackStatus maps the async package's status words onto the router's.
func callbackStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "done", "ok", "succeeded", "success":
		return StatusOK
	case "canceled", "cancelled":
		return StatusCanceled
	default:
		return StatusFailed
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

// StatusHandler serves the job surfaces: GET /api/events/jobs/{id} and its
// /stream sibling. It is a separate handler because the gateway route is
// POST-only and the status routes must stay reachable by the provider that
// submitted the job.
func (r *Router) StatusHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeEnvelope(w, http.StatusMethodNotAllowed, envelope{
				Code: http.StatusMethodNotAllowed, Message: "method not allowed",
			})
			return
		}
		if r.intake == nil {
			writeEnvelope(w, http.StatusNotFound, envelope{Code: http.StatusNotFound, Message: "job status is not enabled"})
			return
		}
		if strings.HasSuffix(req.URL.Path, "/stream") {
			r.serveJobStream(w, req)
			return
		}
		r.serveJob(w, req)
	})
}

// SetIntake installs the asynchronous intake. Until it is set the gateway keeps
// its synchronous behaviour, which is what an embedding without a queue wants.
func (r *Router) SetIntake(intake *Intake) { r.intake = intake }

// Intake exposes the installed intake (nil when the gateway is synchronous).
func (r *Router) Intake() *Intake { return r.intake }
