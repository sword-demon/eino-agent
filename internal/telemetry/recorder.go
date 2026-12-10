package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/callbacks"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"eino-agent/internal/store"
)

const (
	defaultServiceName = "eino-agent"
	flushTimeout       = 5 * time.Second
	// streamDrainTimeout bounds how long a flush waits for a model stream copy
	// to finish; a stuck provider must not hold the turn open.
	streamDrainTimeout = 2 * time.Second
)

// Store is the persistence capability the recorder needs. It is satisfied by
// *store.Store and deliberately narrow so tests can capture one flush.
type Store interface {
	SaveTelemetry(ctx context.Context, calls []store.ModelCall, spans []store.Span) error
}

// Config configures one recorder.
type Config struct {
	// ServiceName is the OTel resource service name.
	ServiceName string
	// ModelName is the model recorded when the callback carries no model name.
	ModelName string
	// Prices converts usage into cost; nil leaves every call unpriced.
	Prices *PriceTable
	// OTLPTraceEndpoint, when set, also ships spans to an OTLP collector.
	OTLPTraceEndpoint string
}

// Recorder owns tracing, cost, metrics and span buffering for one process. A
// nil recorder is valid and does nothing, so callers never need a nil check.
type Recorder struct {
	cfg      Config
	store    Store
	logger   *slog.Logger
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
	// meter owns the process-local instruments; registry serves /metrics.
	meter    *sdkmetric.MeterProvider
	registry *prometheus.Registry
	metrics  *metrics
	spans    *spanBuffer
	now      func() time.Time
	// prices is updated atomically on config hot-reload. Turn.summary reads
	// only this pointer so each turn sees the price table current at flush time.
	prices atomic.Pointer[PriceTable]
}

// TurnAttrs identifies the turn being traced. UserID is copied onto every
// model-call record so per-user quotas and cost reports can filter the ledger.
type TurnAttrs struct {
	SessionID   string
	UserID      string
	TurnID      string
	ProjectPath string
}

// Summary is the usage and cost of one flushed turn.
type Summary struct {
	Usage      Usage
	ModelCalls int
	CostMicros int64
	Currency   string
	Priced     bool
	Unpriced   bool
}

// New builds a recorder with a SQLite span processor and, when configured, an
// OTLP exporter. Observability is always on; a bad OTLP endpoint degrades to
// local-only instead of failing startup.
func New(ctx context.Context, cfg Config, st Store, logger *slog.Logger) (*Recorder, error) {
	if st == nil {
		return nil, errors.New("telemetry store is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	cfg.ServiceName = strings.TrimSpace(cfg.ServiceName)
	if cfg.ServiceName == "" {
		cfg.ServiceName = defaultServiceName
	}
	cfg.ModelName = strings.TrimSpace(cfg.ModelName)

	buffer := newSpanBuffer()
	res := resource.NewSchemaless(attribute.String("service.name", cfg.ServiceName))
	meter, registry, instruments, err := newMetricsProvider(res)
	if err != nil {
		return nil, err
	}
	options := []sdktrace.TracerProviderOption{
		sdktrace.WithSpanProcessor(buffer),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithResource(res),
	}
	if endpoint := strings.TrimSpace(cfg.OTLPTraceEndpoint); endpoint != "" {
		exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
		if err != nil {
			logger.Warn("otlp trace exporter unavailable; spans stay local", "error", err, "endpoint", endpoint)
		} else {
			options = append(options, sdktrace.WithBatcher(loggingExporter{
				inner:    exporter,
				logger:   logger,
				endpoint: endpoint,
			}))
		}
	}

	provider := sdktrace.NewTracerProvider(options...)
	r := &Recorder{
		cfg:      cfg,
		store:    st,
		logger:   logger,
		provider: provider,
		tracer:   provider.Tracer("eino-agent/internal/telemetry"),
		meter:    meter,
		registry: registry,
		metrics:  instruments,
		spans:    buffer,
		now:      time.Now,
	}
	r.prices.Store(cfg.Prices)
	return r, nil
}

// Close flushes and shuts down the tracer and meter providers.
func (r *Recorder) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	var errs []error
	if r.provider != nil {
		errs = append(errs, r.provider.Shutdown(ctx))
	}
	if r.meter != nil {
		errs = append(errs, r.meter.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

// StartTurn opens the turn span. The trace ID is the request ID (or a generated
// one when the caller has none), and any existing span becomes the parent so a
// future HTTP span nests naturally.
func (r *Recorder) StartTurn(ctx context.Context, attrs TurnAttrs) (context.Context, *Turn) {
	if r == nil {
		return ctx, nil
	}
	if existing := turnFrom(ctx); existing != nil {
		return ctx, existing
	}

	spanCtx := ctx
	if !trace.SpanFromContext(ctx).SpanContext().IsValid() {
		traceID := newTraceID()
		if requestID := TraceIDFrom(ctx); requestID != "" {
			traceID = traceIDFor(requestID)
		}
		// A valid remote parent keeps the chosen trace ID; the fabricated span
		// id is dropped again when its parent is missing from the trace batch.
		spanCtx = trace.ContextWithRemoteSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    traceID,
			SpanID:     newSpanID(),
			TraceFlags: trace.FlagsSampled,
			Remote:     true,
		}))
	}

	spanCtx, span := r.tracer.Start(spanCtx, "turn", trace.WithAttributes(
		attribute.String(attrSessionID, attrs.SessionID),
		attribute.String(attrTurnID, attrs.TurnID),
		attribute.String(attrProjectPath, attrs.ProjectPath),
	))
	turn := &Turn{
		recorder:  r,
		traceID:   span.SpanContext().TraceID().String(),
		turnID:    attrs.TurnID,
		sessionID: attrs.SessionID,
		userID:    attrs.UserID,
		span:      span,
		httpState: httpStateFrom(ctx),
		started:   r.now(),
	}
	return context.WithValue(spanCtx, turnKey{}, turn), turn
}

// FlushTurn closes the turn span, then writes its spans and model calls in one
// batch. A cancelled request still flushes what already happened. A save error
// is returned for logging only; it never changes the chat result.
func (r *Recorder) FlushTurn(ctx context.Context, messageID string, runErr error) (Summary, error) {
	if r == nil {
		return Summary{}, nil
	}
	turn := turnFrom(ctx)
	if turn == nil {
		return Summary{}, nil
	}

	// Streaming callbacks record from their own goroutine; finish them first so
	// their spans and model calls are part of this flush.
	turn.waitForStreams(streamDrainTimeout)

	status := "ok"
	if runErr != nil {
		status = "error"
		if ctx.Err() != nil {
			status = "cancelled"
		}
	}
	turn.finish(status, runErr)
	// The HTTP root span cannot be ended here: handlers flush before writing the
	// response, so the middleware ends it once the final status is known and
	// persists it separately. Stamping the identifiers now keeps the turn span's
	// parent valid across the two writes.
	turn.stampHTTPSpan(status)
	spans := r.spans.take(turn.traceID)
	if turn.httpState == nil {
		normalizeRootParents(spans)
	}
	calls := turn.callsSnapshot(messageID)
	r.metrics.recordTurn(ctx, status, secondsSince(turn.started, r.now()))

	// The client may have disconnected, so persist independently of ctx.
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
	defer cancel()
	if err := r.store.SaveTelemetry(flushCtx, calls, spans); err != nil {
		return turn.summary(), fmt.Errorf("flush telemetry: %w", err)
	}
	if turn.httpState != nil {
		// Only a persisted turn batch makes the orphan root span worth saving.
		turn.httpState.flushed.Store(true)
	}
	return turn.summary(), nil
}

// TurnSummary reports the usage accumulated so far without ending the turn. A
// streamed interrupt needs the partial usage before the turn is flushed.
func TurnSummary(ctx context.Context) Summary {
	turn := turnFrom(ctx)
	if turn == nil {
		return Summary{}
	}
	return turn.summary()
}

// CallbacksFrom returns the callback handler installed by StartTurn, or nil
// when telemetry is not active for this context.
func CallbacksFrom(ctx context.Context) []callbacks.Handler {
	turn := turnFrom(ctx)
	if turn == nil {
		return nil
	}
	return []callbacks.Handler{newCallbackHandler(turn)}
}

type recorderKey struct{}
type turnKey struct{}

// WithRecorder attaches the process recorder to an HTTP request context.
func WithRecorder(ctx context.Context, recorder *Recorder) context.Context {
	if recorder == nil {
		return ctx
	}
	return context.WithValue(ctx, recorderKey{}, recorder)
}

// RecorderFrom returns the recorder attached to the context, if any.
func RecorderFrom(ctx context.Context) *Recorder {
	recorder, _ := ctx.Value(recorderKey{}).(*Recorder)
	return recorder
}

// RecordQuotaRejected counts one turn the quota gate turned away. It is safe
// on a nil recorder (metrics off) and never fails: observability must not
// change the rejection response.
func (r *Recorder) RecordQuotaRejected(ctx context.Context, scope string) {
	if r == nil {
		return
	}
	r.metrics.recordQuotaRejected(ctx, scope)
}

// RecordRateLimited counts one request a rate limiter turned away. Like
// RecordQuotaRejected it is nil safe and never changes the response.
func (r *Recorder) RecordRateLimited(ctx context.Context, scope string) {
	if r == nil {
		return
	}
	r.metrics.recordRateLimited(ctx, scope)
}

// RecordAuthRejected counts one request authentication turned away, by reason
// (missing, invalid, revoked). It is nil safe and never changes the response.
func (r *Recorder) RecordAuthRejected(ctx context.Context, reason string) {
	if r == nil {
		return
	}
	r.metrics.recordAuthRejected(ctx, reason)
}

// priceFor prices one model call against the live table. Hot-reload swaps the
// table while turns are running, so callers must not read the startup snapshot
// in cfg.Prices; a nil table means "unpriced" and is handled by Cost.
func (r *Recorder) priceFor(model string, usage Usage) (micros int64, currency, version string, priced bool) {
	table := r.prices.Load()
	micros, priced = table.Cost(model, usage)
	if !priced {
		return 0, "", "", false
	}
	return micros, table.Currency(), table.Version(), true
}

// SetPriceTable atomically replaces the price table used by all subsequent
// Turn.summary() calls. This is the hot-reload path; previously started turns
// that have not yet been flushed will see the new table.
func (r *Recorder) SetPriceTable(pt *PriceTable) {
	if r == nil {
		return
	}
	r.prices.Store(pt)
}

func turnFrom(ctx context.Context) *Turn {
	turn, _ := ctx.Value(turnKey{}).(*Turn)
	return turn
}

// Turn accumulates one turn's calls until FlushTurn. Callbacks may arrive from
// concurrent goroutines, so every mutation takes the lock.
type Turn struct {
	recorder  *Recorder
	traceID   string
	turnID    string
	sessionID string
	userID    string
	span      trace.Span
	// httpState is the request's root span; the middleware ends and persists it
	// after the response, once the final status is known. Nil for non-HTTP runs
	// and tests.
	httpState *httpSpanState
	started   time.Time

	streams sync.WaitGroup

	mu    sync.Mutex
	calls []store.ModelCall
}

// waitForStreams blocks until the streaming callback readers finish or the
// timeout expires; a timed-out reader is abandoned rather than deadlocking.
func (t *Turn) waitForStreams(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		t.streams.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (t *Turn) recordCall(call store.ModelCall) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = append(t.calls, call)
}

func (t *Turn) finish(status string, runErr error) {
	if t.span == nil {
		return
	}
	t.span.SetAttributes(attribute.String(attrStatus, status))
	if runErr != nil {
		t.span.SetAttributes(attribute.String(attrError, truncateError(runErr.Error())))
		t.span.SetStatus(codes.Error, truncateError(runErr.Error()))
	}
	t.span.End()
}

func (t *Turn) callsSnapshot(messageID string) []store.ModelCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	calls := make([]store.ModelCall, len(t.calls))
	copy(calls, t.calls)
	if messageID != "" {
		for i := range calls {
			id := messageID
			calls[i].MessageID = &id
		}
	}
	return calls
}

func (t *Turn) summary() Summary {
	t.mu.Lock()
	defer t.mu.Unlock()
	summary := Summary{ModelCalls: len(t.calls)}
	for _, call := range t.calls {
		summary.Usage.Prompt += call.PromptTokens
		summary.Usage.Cached += call.CachedTokens
		summary.Usage.Completion += call.CompletionTokens
		summary.Usage.Total += call.TotalTokens
		if call.CostMicros == nil {
			summary.Unpriced = true
			continue
		}
		summary.CostMicros += *call.CostMicros
		summary.Priced = true
	}
	// An unpriced turn still names the currency it would have been billed in.
	if summary.Currency == "" {
		if pt := t.recorder.prices.Load(); pt != nil {
			summary.Currency = pt.Currency()
		}
	}
	if summary.Currency == "" {
		summary.Currency = DefaultCurrency
	}
	return summary
}

func truncateError(message string) string {
	const limit = 500
	runes := []rune(strings.TrimSpace(message))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}
