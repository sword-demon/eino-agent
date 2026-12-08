package telemetry

import (
	"context"
	"log/slog"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// loggingExporter turns a remote export failure into a log line. The batch
// processor reports exporter errors to OTel's global handler, which writes to
// stderr and bypasses the app logger; swallowing the error here (after logging
// it) keeps exporting best-effort: spans are already persisted locally, and a
// dead collector must never affect a request or startup.
type loggingExporter struct {
	inner    sdktrace.SpanExporter
	logger   *slog.Logger
	endpoint string
}

func (e loggingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.inner.ExportSpans(ctx, spans); err != nil {
		if ctx.Err() != nil {
			return nil // shutdown cancelled the export; not a collector failure
		}
		e.logger.Warn("otlp trace export failed", "error", err, "endpoint", e.endpoint)
	}
	return nil
}

func (e loggingExporter) Shutdown(ctx context.Context) error {
	return e.inner.Shutdown(ctx)
}
