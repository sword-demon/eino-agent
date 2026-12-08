package telemetry

import (
	"context"
	"encoding/json"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"eino-agent/internal/store"
)

// Attribute keys shared by the recorder, the callback handler and the span
// processor. They are persisted in the span's JSON attributes as-is.
const (
	attrTurnID      = "eino.turn_id"
	attrSessionID   = "eino.session_id"
	attrAgent       = "eino.agent"
	attrModel       = "eino.model"
	attrTool        = "eino.tool"
	attrStatus      = "eino.status"
	attrError       = "eino.error"
	attrProjectPath = "eino.project_path"
	attrCostMicros  = "eino.cost_micros"
	attrCurrency    = "eino.currency"
)

// stringAttr reads one string attribute, returning "" when absent.
func stringAttr(span sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}
	return ""
}

// spanBuffer is the SpanProcessor that keeps ended spans for the turn flush.
// It is deliberately in-memory: telemetry must not add a write per span.
type spanBuffer struct {
	mu    sync.Mutex
	spans map[string][]store.Span
}

func newSpanBuffer() *spanBuffer {
	return &spanBuffer{spans: make(map[string][]store.Span)}
}

func (b *spanBuffer) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (b *spanBuffer) OnEnd(span sdktrace.ReadOnlySpan) {
	converted := spanToStore(span)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spans[converted.TraceID] = append(b.spans[converted.TraceID], converted)
}

func (b *spanBuffer) Shutdown(context.Context) error   { return nil }
func (b *spanBuffer) ForceFlush(context.Context) error { return nil }

// take removes and returns the buffered spans of one trace.
func (b *spanBuffer) take(traceID string) []store.Span {
	b.mu.Lock()
	defer b.mu.Unlock()
	spans := b.spans[traceID]
	delete(b.spans, traceID)
	return spans
}

// discard drops every buffered span of one trace. Requests that never flush a
// turn (validation failures, panics) leave an orphan HTTP span behind; without
// this the buffer would grow for the life of the process.
func (b *spanBuffer) discard(traceID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.spans, traceID)
}

func spanToStore(span sdktrace.ReadOnlySpan) store.Span {
	converted := store.Span{
		ID:           span.SpanContext().SpanID().String(),
		TraceID:      span.SpanContext().TraceID().String(),
		TurnID:       stringAttr(span, attrTurnID),
		SessionID:    stringAttr(span, attrSessionID),
		Name:         span.Name(),
		Kind:         spanKindName(span.SpanKind()),
		Agent:        stringAttr(span, attrAgent),
		Model:        stringAttr(span, attrModel),
		Tool:         stringAttr(span, attrTool),
		Status:       spanStatus(span),
		ErrorMessage: stringAttr(span, attrError),
		StartedAt:    span.StartTime().UTC(),
		DurationMS:   span.EndTime().Sub(span.StartTime()).Milliseconds(),
		Attributes:   attributesJSON(span),
	}
	if parent := span.Parent(); parent.IsValid() && parent.SpanID().IsValid() {
		parentID := parent.SpanID().String()
		converted.ParentSpanID = &parentID
	}
	return converted
}

func spanKindName(kind trace.SpanKind) string {
	switch kind {
	case trace.SpanKindServer:
		return "server"
	case trace.SpanKindClient:
		return "client"
	case trace.SpanKindProducer:
		return "producer"
	case trace.SpanKindConsumer:
		return "consumer"
	default:
		return "internal"
	}
}

func spanStatus(span sdktrace.ReadOnlySpan) string {
	if status := stringAttr(span, attrStatus); status != "" {
		return status
	}
	if span.Status().Code == codes.Error {
		return "error"
	}
	return "ok"
}

func attributesJSON(span sdktrace.ReadOnlySpan) string {
	attrs := make(map[string]any, len(span.Attributes()))
	for _, kv := range span.Attributes() {
		if kv.Value.Type() == attribute.INVALID {
			continue
		}
		attrs[string(kv.Key)] = kv.Value.AsInterface()
	}
	encoded, err := json.Marshal(attrs)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// normalizeRootParents drops parents that are not part of this trace batch, so
// a fabricated remote parent never shows up as a dangling span id.
func normalizeRootParents(spans []store.Span) {
	ids := make(map[string]struct{}, len(spans))
	for _, span := range spans {
		ids[span.ID] = struct{}{}
	}
	for i := range spans {
		if spans[i].ParentSpanID == nil {
			continue
		}
		if _, ok := ids[*spans[i].ParentSpanID]; !ok {
			spans[i].ParentSpanID = nil
		}
	}
}
