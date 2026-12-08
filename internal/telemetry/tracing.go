package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

type traceIDKey struct{}

// WithTraceID records the request ID that becomes this request's trace ID.
// An empty ID is ignored so callers can pass an optional header value.
func WithTraceID(ctx context.Context, requestID string) context.Context {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ctx
	}
	return context.WithValue(ctx, traceIDKey{}, requestID)
}

// TraceIDFrom returns the request ID attached by the HTTP layer, if any.
func TraceIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(traceIDKey{}).(string)
	return value
}

// parseTraceID turns a request UUID into a W3C trace ID. The 32 hex characters
// of a UUID are exactly the width of a trace ID, so no hashing is needed.
func parseTraceID(requestID string) (trace.TraceID, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(requestID), "-", "")
	if len(cleaned) != 32 {
		return trace.TraceID{}, false
	}
	raw, err := hex.DecodeString(cleaned)
	if err != nil {
		return trace.TraceID{}, false
	}
	var id trace.TraceID
	copy(id[:], raw)
	if !id.IsValid() {
		return trace.TraceID{}, false
	}
	return id, true
}

// traceIDFor maps any request ID to a trace ID. UUIDs map directly; other
// client-supplied IDs are hashed so the same ID always finds the same trace.
func traceIDFor(requestID string) trace.TraceID {
	if id, ok := parseTraceID(requestID); ok {
		return id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(requestID)))
	var id trace.TraceID
	copy(id[:], sum[:16])
	if !id.IsValid() {
		return newTraceID()
	}
	return id
}

// TraceIDFor normalizes a request ID to the trace ID it is stored under, so a
// client holding either form addresses the same trace.
func TraceIDFor(requestID string) string {
	return traceIDFor(requestID).String()
}

func newTraceID() trace.TraceID {
	id, err := trace.TraceIDFromHex(strings.ReplaceAll(uuid.NewString(), "-", ""))
	if err != nil {
		// uuid.NewString always yields 32 valid hex characters.
		panic(err)
	}
	return id
}

func newSpanID() trace.SpanID {
	id, err := trace.SpanIDFromHex(strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
	if err != nil {
		panic(err)
	}
	return id
}
