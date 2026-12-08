package telemetry

import (
	"context"
	"net/http"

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

// httpSpanFrom returns the request root span carried by ctx, if any.
func httpSpanFrom(ctx context.Context) trace.Span {
	span, _ := ctx.Value(httpSpanKey{}).(trace.Span)
	return span
}

// finishHTTPSpan stamps the turn identifiers onto the request root span and
// ends it. Ending here, before the buffer is taken, is what makes the HTTP span
// part of the persisted batch; the middleware's later End is a no-op.
func (t *Turn) finishHTTPSpan(status string) {
	if t == nil || t.httpSpan == nil {
		return
	}
	t.httpSpan.SetAttributes(
		attribute.String(attrTurnID, t.turnID),
		attribute.String(attrSessionID, t.sessionID),
		attribute.String(attrStatus, status),
	)
	t.httpSpan.End()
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
		var span trace.Span
		if _, traced := tracedRoutes[route]; traced {
			var spanCtx context.Context
			spanCtx, span = r.startHTTPSpan(ctx, method, route)
			c.Request = c.Request.WithContext(context.WithValue(spanCtx, httpSpanKey{}, span))
		}

		c.Next()

		status := c.Writer.Status()
		r.metrics.recordHTTP(ctx, methodLabel(method), route, status, secondsSince(started, r.now()))
		if span != nil {
			span.SetAttributes(
				attribute.Int("http.response.status_code", status),
				attribute.String(attrStatus, httpMetricStatus(status)),
			)
			if status >= http.StatusInternalServerError {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
			span.End()
		}
		// A request that never started a turn leaves its root span buffered.
		if span != nil {
			if requestID := TraceIDFrom(ctx); requestID != "" {
				r.spans.discard(traceIDFor(requestID).String())
			}
		}
	}
}

// startHTTPSpan opens the request root span. The fabricated remote parent fixes
// the trace ID to the request ID; normalizeRootParents drops the dangling
// parent id when the batch is persisted.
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

func httpMetricStatus(status int) string {
	if status >= http.StatusInternalServerError {
		return "error"
	}
	return "ok"
}
