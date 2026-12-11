package router

import (
	"context"
)

// Route is where a gated report goes next.
type Route string

const (
	// RouteDirect sends the task straight to a worker without a model-level
	// triage pass: the evidence already proves the report is worth reproducing.
	RouteDirect Route = "direct"
	// RouteEscalate sends the task to the full worker budget. It is the path
	// that may pay for a large model twice (once for triage, once for the work),
	// so it is counted separately.
	RouteEscalate Route = "escalate"
)

// CascadeDecision is one classification outcome.
type CascadeDecision struct {
	Route Route
	// Confidence is 0..1: how strongly the evidence suggests the report is
	// reproducible.
	Confidence float64
	// Reason explains the score for logs.
	Reason string
}

// ReproducibilityClassifier decides whether a gated report is obviously
// reproducible. It is deliberately not a large model: its job is to be cheaper
// than the worker it is protecting. A rule set or a small local classifier both
// fit; the interface keeps the router independent of which.
type ReproducibilityClassifier interface {
	Classify(ctx context.Context, ev ChannelEvent, evidence EvidenceVerdict) (CascadeDecision, error)
}

// DefaultCascadeThreshold is the confidence at which a report is considered
// reproducible enough to skip the expensive path.
const DefaultCascadeThreshold = 0.75

// RuleClassifier scores reproducibility from the evidence mix. Each kind of
// evidence carries a different amount of proof: a stack trace pins the failure
// site, two numbered steps describe a trigger, a bare request id only makes it
// traceable.
type RuleClassifier struct {
	// Threshold is the confidence at or above which the direct route is taken.
	// Zero uses DefaultCascadeThreshold.
	Threshold float64
}

// evidenceStrength is the confidence one kind of evidence alone establishes.
var evidenceStrength = map[EvidenceKind]float64{
	EvidenceStackTrace: 0.95,
	EvidenceReproSteps: 0.8,
	EvidenceLogLine:    0.6,
	EvidenceRequestID:  0.5,
}

// Classify implements ReproducibilityClassifier.
func (c RuleClassifier) Classify(ctx context.Context, ev ChannelEvent, evidence EvidenceVerdict) (CascadeDecision, error) {
	if err := ctx.Err(); err != nil {
		return CascadeDecision{}, err
	}
	threshold := c.Threshold
	if threshold <= 0 || threshold > 1 {
		threshold = DefaultCascadeThreshold
	}

	confidence := 0.0
	strongest := ""
	for _, kind := range evidence.Kinds {
		if strength := evidenceStrength[kind]; strength > confidence {
			confidence = strength
			strongest = string(kind)
		}
	}
	// Independent kinds corroborate each other: a stack trace plus the exact
	// repro steps is not merely "as good as the trace", it is better. The second
	// kind is worth more than the third, because two independent observations
	// already move a report from "traceable" to "reproducible".
	if extra := len(evidence.Kinds) - 1; extra > 0 {
		confidence += 0.15 * float64(min(extra, 2))
		strongest += "+corroborated"
	}
	if confidence > 1 {
		confidence = 1
	}

	decision := CascadeDecision{Confidence: confidence}
	if confidence >= threshold {
		decision.Route = RouteDirect
		decision.Reason = "reproducible: " + strongest
	} else {
		decision.Route = RouteEscalate
		decision.Reason = "needs the full worker: weak evidence"
	}
	return decision, nil
}

// classifyForCascade runs the classifier with the router's safety rule: a
// classifier that fails, panics or returns nothing usable escalates. Skipping the
// strong path on a broken classifier would trade a saved model call for a wrong
// answer, which is the wrong direction.
func (r *Router) classifyForCascade(ctx context.Context, ev ChannelEvent, evidence EvidenceVerdict) CascadeDecision {
	if r.classifier == nil {
		return CascadeDecision{Route: RouteDirect, Confidence: 1, Reason: "no classifier configured"}
	}
	decision, err := r.classifier.Classify(ctx, ev, evidence)
	if err != nil {
		r.logger.Warn("reproducibility classifier failed; escalating",
			"event_id", ev.ID, "error", err)
		return CascadeDecision{Route: RouteEscalate, Reason: "classifier failed"}
	}
	if decision.Route != RouteDirect && decision.Route != RouteEscalate {
		r.logger.Warn("reproducibility classifier returned an unknown route; escalating",
			"event_id", ev.ID, "route", string(decision.Route))
		return CascadeDecision{Route: RouteEscalate, Reason: "classifier returned no route"}
	}
	return decision
}

// cascadeMetadataKey is stamped on a dispatched task so the worker side (and an
// operator reading a trace) can tell an escalated run from a direct one.
const cascadeMetadataKey = "cascade"

// cacheHitMetadataKey marks a result that was served from the semantic cache.
const cacheHitMetadataKey = "cache_hit"
