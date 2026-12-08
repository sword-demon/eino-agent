package telemetry

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// failingExporter rejects every batch, simulating a dead collector.
type failingExporter struct{ err error }

func (e failingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return e.err
}

func (e failingExporter) Shutdown(context.Context) error { return nil }

func TestLoggingExporterReportsFailureAndSwallowsIt(t *testing.T) {
	var logs syncBuffer
	exporter := loggingExporter{
		inner:    failingExporter{err: errors.New("collector refused connection")},
		logger:   captureLogger(&logs),
		endpoint: "http://collector:4318/v1/traces",
	}

	err := exporter.ExportSpans(context.Background(), nil)

	if err != nil {
		t.Fatalf("ExportSpans = %v, want the failure swallowed after logging", err)
	}
	got := logs.String()
	if !strings.Contains(got, "collector refused connection") || !strings.Contains(got, "otlp trace export failed") {
		t.Fatalf("export failure was not logged: %s", got)
	}
}

func TestLoggingExporterStaysQuietWhenShutdownCancelsExport(t *testing.T) {
	var logs syncBuffer
	exporter := loggingExporter{
		inner:    failingExporter{err: context.Canceled},
		logger:   captureLogger(&logs),
		endpoint: "http://collector:4318/v1/traces",
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := exporter.ExportSpans(ctx, nil); err != nil {
		t.Fatalf("ExportSpans = %v, want nil", err)
	}
	if got := logs.String(); got != "" {
		t.Fatalf("shutdown cancellation logged as a failure: %s", got)
	}
}
