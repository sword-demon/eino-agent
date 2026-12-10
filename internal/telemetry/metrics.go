package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

// Metric label keys. They are deliberately low-cardinality: session, user and
// trace identifiers never become labels, or Prometheus would grow one series
// per conversation.
const (
	labelMethod = "method"
	labelRoute  = "route"
	labelStatus = "status"
	labelScope  = "scope"
	labelAgent  = "agent"
	labelModel  = "model"
	labelKind   = "kind"
	labelName   = "name"
	labelReason = "reason"
)

// Token kinds reported by model_tokens_total.
const (
	tokenKindPrompt     = "prompt"
	tokenKindCached     = "cached"
	tokenKindCompletion = "completion"
)

// Rate limit scopes. The scope label distinguishes the two limiter layers and
// nothing else, so it stays bounded at two values.
const (
	RateLimitScopeIP   = "ip"
	RateLimitScopeUser = "user"
)

// Auth rejection reasons. The reason label answers "was this a bad token or a
// revoked one", so it is a closed set of three.
const (
	AuthRejectReasonMissing = "missing"
	AuthRejectReasonInvalid = "invalid"
	AuthRejectReasonRevoked = "revoked"
)

// latencyBuckets are second-level boundaries: an agent turn takes seconds, a
// model call a fraction of one. Sub-millisecond buckets would only add noise.
var latencyBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// metrics holds the process-local instruments. The Prometheus exporter appends
// units and the _total suffix, so http.requests becomes http_requests_total and
// http.request.duration (unit s) becomes http_request_duration_seconds.
type metrics struct {
	httpRequests metric.Int64Counter
	httpDuration metric.Float64Histogram

	turns         metric.Int64Counter
	turnDuration  metric.Float64Histogram
	modelCalls    metric.Int64Counter
	modelTokens   metric.Int64Counter
	modelDuration metric.Float64Histogram
	costMicros    metric.Int64Counter
	toolCalls     metric.Int64Counter
	toolDuration  metric.Float64Histogram
	quotaRejected metric.Int64Counter

	rateLimitRejected metric.Int64Counter
	authRejected      metric.Int64Counter
}

// newMetrics registers every instrument on the recorder's meter. The set is
// fixed by the observability spec; adding one is a deliberate schema change.
func newMetrics(provider metric.MeterProvider) (*metrics, error) {
	meter := provider.Meter("eino-agent/internal/telemetry")
	histogram := func(name, description string) (metric.Float64Histogram, error) {
		return meter.Float64Histogram(name,
			metric.WithUnit("s"),
			metric.WithDescription(description),
			metric.WithExplicitBucketBoundaries(latencyBuckets...),
		)
	}

	var m metrics
	var err error
	if m.httpRequests, err = meter.Int64Counter("http.requests",
		metric.WithDescription("HTTP requests by method, route and status")); err != nil {
		return nil, fmt.Errorf("create http.requests: %w", err)
	}
	if m.httpDuration, err = histogram("http.request.duration",
		"HTTP request duration in seconds"); err != nil {
		return nil, err
	}
	if m.turns, err = meter.Int64Counter("agent.turns",
		metric.WithDescription("Agent turns by status")); err != nil {
		return nil, fmt.Errorf("create agent.turns: %w", err)
	}
	if m.turnDuration, err = histogram("agent.turn.duration",
		"Agent turn duration in seconds"); err != nil {
		return nil, err
	}
	if m.modelCalls, err = meter.Int64Counter("model.calls",
		metric.WithDescription("Model calls by agent, model and status")); err != nil {
		return nil, fmt.Errorf("create model.calls: %w", err)
	}
	if m.modelTokens, err = meter.Int64Counter("model.tokens",
		metric.WithDescription("Model tokens by agent, model and kind")); err != nil {
		return nil, fmt.Errorf("create model.tokens: %w", err)
	}
	if m.modelDuration, err = histogram("model.call.duration",
		"Model call duration in seconds"); err != nil {
		return nil, err
	}
	if m.costMicros, err = meter.Int64Counter("cost.micros",
		metric.WithDescription("Priced model call cost in micro currency units")); err != nil {
		return nil, fmt.Errorf("create cost.micros: %w", err)
	}
	if m.toolCalls, err = meter.Int64Counter("tool.calls",
		metric.WithDescription("Tool calls by tool name and status")); err != nil {
		return nil, fmt.Errorf("create tool.calls: %w", err)
	}
	if m.toolDuration, err = histogram("tool.call.duration",
		"Tool call duration in seconds"); err != nil {
		return nil, err
	}
	if m.quotaRejected, err = meter.Int64Counter("quota.rejected",
		metric.WithDescription("Turns rejected by the quota gate, by quota scope")); err != nil {
		return nil, fmt.Errorf("create quota.rejected: %w", err)
	}
	if m.rateLimitRejected, err = meter.Int64Counter("rate_limit.rejected",
		metric.WithDescription("Requests rejected by the rate limiter, by limiter scope")); err != nil {
		return nil, fmt.Errorf("create rate_limit.rejected: %w", err)
	}
	if m.authRejected, err = meter.Int64Counter("auth.rejected",
		metric.WithDescription("Requests rejected by bearer-token authentication, by reason")); err != nil {
		return nil, fmt.Errorf("create auth.rejected: %w", err)
	}
	return &m, nil
}

// recordQuotaRejected counts one turn the quota gate turned away.
func (m *metrics) recordQuotaRejected(ctx context.Context, scope string) {
	if m == nil {
		return
	}
	m.quotaRejected.Add(ctx, 1, metric.WithAttributes(attribute.String(labelScope, scope)))
}

// recordRateLimited counts one request a limiter turned away. Unknown scopes
// are dropped rather than exported: the label is a closed set of two.
func (m *metrics) recordRateLimited(ctx context.Context, scope string) {
	if m == nil {
		return
	}
	if scope != RateLimitScopeIP && scope != RateLimitScopeUser {
		return
	}
	m.rateLimitRejected.Add(ctx, 1, metric.WithAttributes(attribute.String(labelScope, scope)))
}

// recordAuthRejected counts one request authentication turned away. Unknown
// reasons are dropped rather than exported: the label is a closed set of three.
func (m *metrics) recordAuthRejected(ctx context.Context, reason string) {
	if m == nil {
		return
	}
	switch reason {
	case AuthRejectReasonMissing, AuthRejectReasonInvalid, AuthRejectReasonRevoked:
	default:
		return
	}
	m.authRejected.Add(ctx, 1, metric.WithAttributes(attribute.String(labelReason, reason)))
}

// recordHTTP counts one finished HTTP request.
func (m *metrics) recordHTTP(ctx context.Context, method, route string, status int, seconds float64) {
	if m == nil {
		return
	}
	attrs := metric.WithAttributes(
		attribute.String(labelMethod, method),
		attribute.String(labelRoute, route),
		attribute.String(labelStatus, httpStatusLabel(status)),
	)
	m.httpRequests.Add(ctx, 1, attrs)
	m.httpDuration.Record(ctx, seconds,
		metric.WithAttributes(
			attribute.String(labelMethod, method),
			attribute.String(labelRoute, route),
		))
}

// recordTurn counts one finished agent turn and its duration.
func (m *metrics) recordTurn(ctx context.Context, status string, seconds float64) {
	if m == nil {
		return
	}
	attrs := metric.WithAttributes(attribute.String(labelStatus, status))
	m.turns.Add(ctx, 1, attrs)
	m.turnDuration.Record(ctx, seconds)
}

// recordModelCall counts one model call with its tokens, duration and cost.
// costMicros is nil for an unpriced model; no cost series is then touched.
func (m *metrics) recordModelCall(ctx context.Context, call modelCallMetric) {
	if m == nil {
		return
	}
	callAttrs := metric.WithAttributes(
		attribute.String(labelAgent, call.agent),
		attribute.String(labelModel, call.model),
		attribute.String(labelStatus, call.status),
	)
	m.modelCalls.Add(ctx, 1, callAttrs)
	m.modelDuration.Record(ctx, call.seconds, metric.WithAttributes(
		attribute.String(labelAgent, call.agent),
		attribute.String(labelModel, call.model),
	))

	agentModel := []attribute.KeyValue{
		attribute.String(labelAgent, call.agent),
		attribute.String(labelModel, call.model),
	}
	for _, token := range []struct {
		kind  string
		value int
	}{
		{tokenKindPrompt, call.usage.Prompt},
		{tokenKindCached, call.usage.Cached},
		{tokenKindCompletion, call.usage.Completion},
	} {
		if token.value <= 0 {
			continue
		}
		m.modelTokens.Add(ctx, int64(token.value), metric.WithAttributes(append(agentModel,
			attribute.String(labelKind, token.kind))...))
	}
	if call.costMicros != nil && *call.costMicros > 0 {
		m.costMicros.Add(ctx, *call.costMicros, metric.WithAttributes(agentModel...))
	}
}

// recordToolCall counts one finished tool call and its duration.
func (m *metrics) recordToolCall(ctx context.Context, name, status string, seconds float64) {
	if m == nil {
		return
	}
	m.toolCalls.Add(ctx, 1, metric.WithAttributes(
		attribute.String(labelName, name),
		attribute.String(labelStatus, status),
	))
	m.toolDuration.Record(ctx, seconds, metric.WithAttributes(
		attribute.String(labelName, name),
	))
}

// modelCallMetric is the subset of a finished model call the metrics need.
type modelCallMetric struct {
	agent      string
	model      string
	status     string
	usage      Usage
	costMicros *int64
	seconds    float64
}

func httpStatusLabel(status int) string {
	if status <= 0 {
		return "0"
	}
	return strconv.Itoa(status)
}

// methodLabel bounds the method label. Go accepts arbitrary RFC 7230 method
// tokens, including on requests that never match a route, so echoing the raw
// method would let any client grow http_requests_total without limit.
func methodLabel(method string) string {
	switch method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return method
	default:
		return "other"
	}
}

// newMetricsProvider builds the Prometheus-backed meter provider. Every
// recorder owns a private registry so parallel tests cannot collide on the
// global default one, and Go/process collectors are registered explicitly
// because the default registry's built-ins do not follow.
func newMetricsProvider(res *resource.Resource) (*sdkmetric.MeterProvider, *prometheus.Registry, *metrics, error) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	exporter, err := otelprom.New(
		otelprom.WithRegisterer(registry),
		// Scope labels add three identical labels to every series; the
		// instrumentation scope is fixed and carries no operational value.
		otelprom.WithoutScopeInfo(),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build prometheus exporter: %w", err)
	}
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(exporter),
		sdkmetric.WithResource(res),
	)
	instruments, err := newMetrics(provider)
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, nil, nil, err
	}
	return provider, registry, instruments, nil
}

// MetricsHandler serves the Prometheus text exposition for this recorder.
func (r *Recorder) MetricsHandler() http.Handler {
	if r == nil || r.registry == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{})
}
