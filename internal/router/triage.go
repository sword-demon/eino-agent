package router

import (
	"context"
)

// Triage is the first-stage screen: the cheap judgement that decides whether an
// event is worth the router's attention at all.
//
// It is an interface because the deployment decides what "cheap" means. The rule
// implementation (RuleFilter) is free; a model-backed implementation is possible
// and is what the budget breaker below exists to ration. Whatever the
// implementation, it must not be more expensive than the work it prevents.
type Triage interface {
	Screen(ctx context.Context, ev ChannelEvent) (Verdict, error)
}

// RuleTriage adapts a Filter to Triage, so a deployment can mix a model triage
// with a rule fallback without two interfaces in the wiring.
type RuleTriage struct{ Filter Filter }

// Screen implements Triage.
func (t RuleTriage) Screen(ctx context.Context, ev ChannelEvent) (Verdict, error) {
	if t.Filter == nil {
		return Verdict{Relevant: true, Kind: Classify(ev), Score: 1, Reason: "no filter configured"}, nil
	}
	return t.Filter.Screen(ctx, ev)
}

// screen runs the first stage under the breaker's permission.
//
// The fallback order is what makes the degradation safe: a model triage that
// errors, or that the budget has taken away, falls back to the rules rather than
// admitting everything. Only when no rule filter is configured either does the
// system default to admitting, which is the documented behaviour of an
// unfiltered router.
func (r *Router) screen(ctx context.Context, ev ChannelEvent, mode Mode) (Verdict, error) {
	if mode == ModeFull && r.triage != nil {
		verdict, err := r.triage.Screen(ctx, ev)
		if err == nil {
			return verdict, nil
		}
		r.logger.Warn("model triage failed; falling back to the rule screen",
			"event_id", ev.ID, "error", err)
	}
	if r.filter != nil {
		return r.filter.Screen(ctx, ev)
	}
	if r.triage != nil {
		// No rules configured: use the triage even in a degraded mode rather than
		// admit everything unexamined.
		return r.triage.Screen(ctx, ev)
	}
	return Verdict{Relevant: true, Kind: Classify(ev), Score: 1, Reason: "no screen configured"}, nil
}

// TriageReport is what the four cost layers concluded about one event, kept for
// tests and for the structured log line.
type TriageReport struct {
	Fingerprint Fingerprint
	Mode        Mode
	// DuplicateLayer names the layer that short-circuited, when one did:
	// "transport", "filtered_replay", "semantic", "budget".
	DuplicateLayer string
	Vector         []float64
	// Scope is the permission scope the vector was compared under.
	Scope string
}

// screenCheap runs the four cost layers ahead of the triage and reports what it
// found. Layers run in ascending order of cost:
//
//	L1 byte fingerprint   — free
//	L2 filtered verdict   — free
//	L3 budget breaker     — free (only decides how much permission remains)
//	L4 semantic duplicate — one embedding, and only in full mode
//
// The semantic layer is last because it is the only one that costs a model call
// itself: running it before the free layers would pay for events they would have
// discarded.
func (r *Router) screenCheap(ctx context.Context, ev ChannelEvent) TriageReport {
	report := TriageReport{Mode: ModeFull, Scope: r.permissionVersionOf(ev)}
	report.Fingerprint = FingerprintOf(ev, report.Scope)

	if r.dedupe != nil {
		// L1: the same bytes arriving twice (a provider resend).
		if r.dedupe.filtered.has(report.Fingerprint) {
			report.DuplicateLayer = "filtered_replay"
			r.stats.dedupedFiltered.Add(1)
			return report
		}
		if r.dedupe.bytes.has(report.Fingerprint) {
			report.DuplicateLayer = "transport"
			r.stats.dedupedTransport.Add(1)
			return report
		}
	}

	// L3: how much model permission is left in this window. It runs before the
	// semantic layer because that layer is itself a model call.
	if r.budget != nil {
		decision := r.budget.Allow(ev)
		report.Mode = decision.Mode
		if decision.Mode != ModeFull {
			r.logger.Info("triage budget degraded",
				"event_id", ev.ID, "mode", string(decision.Mode),
				"reason", decision.Reason, "consumed", decision.Consumed,
				"limit", decision.Limit)
		}
		if decision.Mode == ModeWhitelistOnly && !r.budget.Whitelisted(ev) {
			report.DuplicateLayer = "budget"
			r.stats.budgetShed.Add(1)
			return report
		}
	}

	// L4: the same content phrased differently, under the same permission scope.
	if report.Mode == ModeFull && r.dedupe != nil && r.dedupe.semantic != nil {
		vector := r.embedVector(ctx, ev)
		if len(vector) > 0 {
			report.Vector = vector
			report.Scope = r.permissionVersionOf(ev)
			if filtered, hit := r.dedupe.semantic.lookup(vector, report.Scope); hit {
				report.DuplicateLayer = "semantic"
				r.stats.dedupedSemantic.Add(1)
				// A semantic hit on a previously filtered event is a filtered
				// replay; on an admitted one it is a duplicate of live work.
				if filtered {
					report.DuplicateLayer = "filtered_replay"
				}
				return report
			}
		}
	}

	return report
}

// shortCircuit turns a duplicate-layer report into the answer the caller sees. An
// event answered here costs no model call, no dispatch and no shared-context slot.
func (r *Router) shortCircuit(ev ChannelEvent, report TriageReport) (Handled, error) {
	switch report.DuplicateLayer {
	case "transport", "semantic":
		r.logger.Debug("duplicate event short-circuited",
			"event_id", ev.ID, "layer", report.DuplicateLayer)
		return Handled{Duplicate: true, DedupeLayer: report.DuplicateLayer}, nil
	case "filtered_replay":
		return Handled{
			Filtered:     true,
			FilterReason: "already judged as noise within the verdict window",
			DedupeLayer:  report.DuplicateLayer,
		}, nil
	default: // "budget"
		return Handled{
			Filtered:     true,
			FilterReason: "triage budget exhausted; source is not whitelisted",
			DedupeLayer:  report.DuplicateLayer,
		}, nil
	}
}

// rememberSemantic records what the triage concluded, so a rephrased repeat can be
// short-circuited without paying for the triage again.
func (r *Router) rememberSemantic(report TriageReport, filtered bool) {
	if r.dedupe == nil || r.dedupe.semantic == nil || len(report.Vector) == 0 {
		return
	}
	r.dedupe.semantic.remember(report.Vector, report.Scope, filtered)
}
