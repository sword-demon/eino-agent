package router

import (
	"context"
	"strings"
)

// This file is the cost-control seam of the dispatch path. Three layers sit
// between "an event was admitted" and "a worker is paid":
//
//	evidence gate → semantic cache → reproducibility cascade → dispatch
//
// Each layer is optional and each fails towards doing the work rather than
// towards silently dropping it: a cache that cannot embed, a gate that errors and
// a classifier that fails all end in a dispatch, because a saved model call is
// never worth losing a real report.

// checkCache answers an event from the semantic cache when a version-compatible
// entry exists. It returns the vector it computed, so the dispatch path can reuse
// it instead of embedding the same text twice.
//
// Order is deliberate: an exact repeat is answered without any model call, and
// only a paraphrase pays for one embedding.
func (r *Router) checkCache(ctx context.Context, ev ChannelEvent) (Result, bool, []float64) {
	if r.cache == nil || r.embedder == nil {
		return Result{}, false, nil
	}
	text := eventText(ev)
	if strings.TrimSpace(text) == "" {
		return Result{}, false, nil
	}
	permission := r.permissionVersionOf(ev)
	if cached, hit := r.cache.LookupExact(ctx, text, r.modelVersion, permission); hit {
		return cached, true, nil
	}
	vector := r.embedVector(ctx, ev)
	if len(vector) == 0 {
		// A failed embedding is a cache miss, not a failure: the work still runs.
		return Result{}, false, nil
	}
	cached, hit := r.cache.Lookup(ctx, vector, r.modelVersion, permission)
	return cached, hit, vector
}

// rememberCandidate keeps the text and vector of a dispatched task so its result
// can be cached when it comes back. The map is bounded by the number of tasks in
// flight, which the worker pool already bounds.
func (r *Router) rememberCandidate(taskID string, ev ChannelEvent, vector []float64) {
	if r.cache == nil || r.embedder == nil || taskID == "" {
		return
	}
	r.candidatesMu.Lock()
	r.pendingCandidates[taskID] = cacheCandidate{
		text:              eventText(ev),
		vector:            vector,
		permissionVersion: r.permissionVersionOf(ev),
	}
	r.candidatesMu.Unlock()
}

// takeCandidate removes and returns the cache input for one finished task.
func (r *Router) takeCandidate(taskID string) (cacheCandidate, bool) {
	r.candidatesMu.Lock()
	defer r.candidatesMu.Unlock()
	candidate, ok := r.pendingCandidates[taskID]
	if ok {
		delete(r.pendingCandidates, taskID)
	}
	return candidate, ok
}

// storeResult caches a successful result against the input that produced it.
func (r *Router) storeResult(result Result) {
	if r.cache == nil || result.Status != StatusOK {
		return
	}
	candidate, ok := r.takeCandidate(result.TaskID)
	if !ok || len(candidate.vector) == 0 {
		return
	}
	// The store is not tied to a request: a cancelled HTTP call must not throw
	// away an answer that was already paid for.
	r.cache.Store(context.Background(), candidate.vector, result,
		r.modelVersion, candidate.permissionVersion, candidate.text)
}

// deliverCachedResult sends a cached answer to the channel that asked. It goes
// through the same formatter as a fresh result: a cache hit is invisible to the
// reader, which is the point.
func (r *Router) deliverCachedResult(ev ChannelEvent, cached Result) {
	if r.notifier == nil {
		return
	}
	// Report the answer under the event that asked for it. The task id of the run
	// that produced it stays in the log line at the call site; showing it to a
	// reader who never ran that task is confusing and occasionally alarming.
	r.logger.Info("reusing a cached answer",
		"event_id", ev.ID, "source_task_id", cached.TaskID, "kind", cached.Kind)
	cached.TaskID = ev.ID
	channel := strings.TrimSpace(ev.Channel)
	if channel == "" || channel == callbackChannel {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	text, err := r.formatter.Format(ctx, channel, cached)
	if err != nil {
		text = formatNotification(cached)
	}
	if err := r.notifier.Notify(ctx, channel, text); err != nil {
		r.logger.Warn("notify cached result failed", "event_id", ev.ID, "channel", channel, "error", err)
	}
}

// routeCascade stamps the reproducibility route on a gated task. It never
// re-runs the gate: the verdict was computed once, before the cache, so this step
// costs no I/O at all.
func (r *Router) routeCascade(ctx context.Context, ev ChannelEvent, task *Task, evidence EvidenceVerdict) {
	if task.Metadata == nil {
		task.Metadata = map[string]string{}
	}
	task.Metadata["evidence"] = strings.Join(verdictStrings(evidence), "+")

	decision := r.classifyForCascade(ctx, ev, evidence)
	switch decision.Route {
	case RouteDirect:
		r.stats.cascadeDirect.Add(1)
		task.Metadata[cascadeMetadataKey] = string(RouteDirect)
		// The cheap kind is the whole saving: a lite worker takes far fewer model
		// turns than the full one. Without this rewrite the "direct" route would
		// cost exactly as much as the escalated one.
		if task.Kind == KindRepro {
			task.Kind = KindReproLite
		}
	default:
		r.stats.cascadeEscalated.Add(1)
		task.Metadata[cascadeMetadataKey] = string(RouteEscalate)
		// An escalated run is the expensive one; it deserves the queue priority
		// that reflects the money already spent on triage.
		if task.Priority < 8 {
			task.Priority = 8
		}
	}
	stats := r.Stats()
	r.logger.Info("cascade routed a report",
		"event_id", ev.ID,
		"route", string(decision.Route),
		"confidence", decision.Confidence,
		"reason", decision.Reason,
		"escalation_ratio", stats.EscalationRatio())
}

// replyClarification sends the templated request for the missing detail. It is a
// constant, not a generation: asking "please paste the stack trace" must not cost
// a model call.
func (r *Router) replyClarification(ev ChannelEvent, reason string) {
	if r.notifier == nil {
		// Without a notifier the clarification only exists in the gateway
		// response and this log line. Saying so once per refusal is what keeps
		// the refusal observable instead of silent.
		r.logger.Info("clarification generated but no notifier is configured",
			"event_id", ev.ID, "reason", reason, "clarification", ClarificationTemplate)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	if err := r.notifier.Notify(ctx, ev.Channel, ClarificationTemplate); err != nil {
		r.logger.Warn("notify clarification failed",
			"event_id", ev.ID, "reason", reason, "error", err)
	}
}

// eventText is the canonical text of an event for matching and embedding. It
// excludes the id and actor: the same report forwarded by two people is the same
// report.
func eventText(ev ChannelEvent) string {
	subject := strings.TrimSpace(ev.Subject)
	body := strings.TrimSpace(ev.Body)
	if subject == "" {
		return body
	}
	if body == "" {
		return subject
	}
	return subject + "\n" + body
}

// permissionVersionOf resolves the permission scope a cached answer belongs to.
func (r *Router) permissionVersionOf(ev ChannelEvent) string {
	if r.permissionVersion != nil {
		return strings.TrimSpace(r.permissionVersion(ev))
	}
	if version := strings.TrimSpace(ev.Metadata["permission_version"]); version != "" {
		return version
	}
	return strings.TrimSpace(ev.Metadata["user_id"])
}

// verdictStrings renders evidence kinds for the task metadata.
func verdictStrings(verdict EvidenceVerdict) []string {
	labels := make([]string, 0, len(verdict.Kinds))
	for _, kind := range verdict.Kinds {
		labels = append(labels, string(kind))
	}
	return labels
}

// embedVector embeds the event text. It depends only on the embedder: the result
// cache and the semantic duplicate layer both need a vector, and one of them may be
// enabled without the other. A failure yields nil, which turns every caller into a
// no-op rather than a second paid embedding call.
func (r *Router) embedVector(ctx context.Context, ev ChannelEvent) []float64 {
	if r.embedder == nil {
		return nil
	}
	text := eventText(ev)
	if strings.TrimSpace(text) == "" {
		return nil
	}
	vectors, err := r.embedder.EmbedStrings(ctx, []string{text})
	if err != nil || len(vectors) == 0 {
		return nil
	}
	return vectors[0]
}

// dropCandidate releases the cache input of a task that will never produce a
// result.
func (r *Router) dropCandidate(taskID string) {
	if r.cache == nil || r.embedder == nil || taskID == "" {
		return
	}
	r.candidatesMu.Lock()
	delete(r.pendingCandidates, taskID)
	r.candidatesMu.Unlock()
}

// escalatedFromKey marks a task that was dispatched as the full follow-up of an
// inconclusive lite pass, so the result path cannot escalate again.
const escalatedFromKey = "escalated_from"

// liteInconclusiveMarkers are the ways the lite instruction tells the model to
// admit it could not finish. They are matched on the output rather than trusted
// from a model-authored flag, because the output is what a reader sees anyway.
var liteInconclusiveMarkers = []string{
	"需要完整复现", "信息不足", "无法定位", "需要更多信息", "无法复现",
	"need the full", "insufficient information", "cannot reproduce", "cannot locate",
}

// liteInconclusive reports whether a lite result is a hand-over rather than an
// answer.
func liteInconclusive(output string) bool {
	text := strings.ToLower(output)
	for _, marker := range liteInconclusiveMarkers {
		if strings.Contains(text, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

// escalateLiteResult dispatches one full-worker follow-up when a cheap pass could
// not finish. It reports whether it escalated, so the caller knows not to cache
// the inconclusive output.
//
// Escalation happens at most once per chain: the follow-up task carries
// escalated_from=repro_lite and cannot itself escalate, which is what keeps a
// report from bouncing between the two budgets forever.
func (r *Router) escalateLiteResult(task Task, result Result) bool {
	if r.dispatcher == nil || result.Status != StatusOK {
		return false
	}
	if task.Metadata[cascadeMetadataKey] != string(RouteDirect) {
		return false
	}
	if task.Metadata[escalatedFromKey] != "" {
		return false
	}
	if !liteInconclusive(result.Output) {
		return false
	}

	followUp := Task{
		ID:          r.newTaskID(),
		Kind:        KindRepro,
		Instruction: task.Instruction,
		Channel:     task.Channel,
		EventID:     task.EventID,
		Priority:    8,
		Metadata:    cloneMetadata(task.Metadata),
	}
	if followUp.Metadata == nil {
		followUp.Metadata = map[string]string{}
	}
	followUp.Metadata[cascadeMetadataKey] = string(RouteEscalate)
	followUp.Metadata[escalatedFromKey] = KindReproLite
	followUp.Metadata["escalation_reason"] = "lite pass inconclusive"

	r.shared.StartTask(followUp)
	if _, err := r.dispatcher.Dispatch(context.Background(), followUp); err != nil {
		r.shared.AbandonTask(followUp.ID)
		r.logger.Warn("escalating an inconclusive lite pass failed",
			"task_id", task.ID, "event_id", task.EventID, "error", err)
		return false
	}
	r.stats.cascadeEscalated.Add(1)
	stats := r.Stats()
	r.logger.Info("lite pass inconclusive; escalated to the full worker",
		"task_id", task.ID,
		"follow_up_task_id", followUp.ID,
		"event_id", task.EventID,
		"escalation_ratio", stats.EscalationRatio())
	return true
}

// cloneMetadata copies a string map.
func cloneMetadata(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[string]string, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}
