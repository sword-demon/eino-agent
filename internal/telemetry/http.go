package telemetry

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// tracedRoutes are the only requests that open a server span and persist a
// span tree. Other endpoints still contribute HTTP metrics.
var tracedRoutes = map[string]struct{}{
	"/api/chat":        {},
	"/api/chat/stream": {},
	"/api/chat/resume": {},
}

// metricsExemptRoutes are infrastructure endpoints. Counting scrapes and health
// checks would drown the real traffic series.
var metricsExemptRoutes = map[string]struct{}{
	"/metrics": {},
	"/healthz": {},
}

type httpSpanKey struct{}

// httpSpanState is the request root span shared by the middleware and the turn.
// The turn stamps the identifiers the spans table requires; the middleware ends
// the span after c.Next so the final response status is recorded. flushed says
// the turn batch already reached the store, so the root span still needs its
// own write.
type httpSpanState struct {
	span    trace.Span
	traceID string
	spanID  string
	flushed atomic.Bool
}

// httpStateFrom returns the request root span carried by ctx, if any.
func httpStateFrom(ctx context.Context) *httpSpanState {
	state, _ := ctx.Value(httpSpanKey{}).(*httpSpanState)
	return state
}

// stampHTTPSpan puts the identifiers the spans table requires on the request
// root span. It deliberately does not end the span: handlers flush before they
// write the response, so the middleware ends it after c.Next when the final
// status is known.
func (t *Turn) stampHTTPSpan(status string) {
	if t == nil || t.httpState == nil {
		return
	}
	t.httpState.span.SetAttributes(
		attribute.String(attrTurnID, t.turnID),
		attribute.String(attrSessionID, t.sessionID),
		attribute.String(attrStatus, status),
	)
}

// saveHTTPRoot persists the request root span after the response completed. The
// turn batch was written earlier; this small second write is what lets the root
// carry the final HTTP status without holding the turn open.
func (r *Recorder) saveHTTPRoot(ctx context.Context, state *httpSpanState) {
	spans := r.spans.take(state.traceID)
	root := -1
	for i := range spans {
		if spans[i].ID == state.spanID {
			root = i
			break
		}
	}
	if root < 0 {
		r.logger.Warn("http root span missing from buffer", "trace_id", state.traceID)
		return
	}
	// The root's parent is the fabricated remote span from startHTTPSpan.
	spans[root].ParentSpanID = nil

	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
	defer cancel()
	if err := r.store.SaveTelemetry(flushCtx, nil, spans); err != nil {
		r.logger.Warn("flush http span", "error", err, "trace_id", state.traceID)
	}
}

// Middleware records HTTP metrics for every route and a server span for chat
// requests. The span root uses the request ID as its trace ID, so the whole
// turn shares one trace even though it starts inside a handler.
func (r *Recorder) Middleware() gin.HandlerFunc {
	if r == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		method := c.Request.Method
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		if _, exempt := metricsExemptRoutes[route]; exempt {
			c.Next()
			return
		}

		started := r.now()
		var state *httpSpanState
		if _, traced := tracedRoutes[route]; traced {
			var spanCtx context.Context
			var span trace.Span
			spanCtx, span = r.startHTTPSpan(ctx, method, route)
			state = &httpSpanState{
				span:    span,
				traceID: span.SpanContext().TraceID().String(),
				spanID:  span.SpanContext().SpanID().String(),
			}
			c.Request = c.Request.WithContext(context.WithValue(spanCtx, httpSpanKey{}, state))
		}

		c.Next()

		status := c.Writer.Status()
		r.metrics.recordHTTP(ctx, methodLabel(method), route, status, secondsSince(started, r.now()))
		if state == nil {
			return
		}
		state.span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= http.StatusInternalServerError {
			// Keep the turn status for 2xx/4xx responses; a server error wins.
			state.span.SetAttributes(attribute.String(attrStatus, "error"))
			state.span.SetStatus(codes.Error, http.StatusText(status))
		}
		state.span.End()
		if state.flushed.Load() {
			r.saveHTTPRoot(ctx, state)
			return
		}
		// A request that never flushed a turn leaves its root span buffered.
		r.spans.discard(state.traceID)
	}
}

// startHTTPSpan opens the request root span. The fabricated remote parent fixes
// the trace ID to the request ID; saveHTTPRoot drops the dangling parent id when
// the root is persisted.
func (r *Recorder) startHTTPSpan(ctx context.Context, method, route string) (context.Context, trace.Span) {
	if !trace.SpanFromContext(ctx).SpanContext().IsValid() {
		if requestID := TraceIDFrom(ctx); requestID != "" {
			ctx = trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
				TraceID:    traceIDFor(requestID),
				SpanID:     newSpanID(),
				TraceFlags: trace.FlagsSampled,
				Remote:     true,
			}))
		}
	}
	return r.tracer.Start(ctx, "HTTP "+method+" "+route,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("http.request.method", method),
			attribute.String("http.route", route),
		))
}
