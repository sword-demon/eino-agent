package httpx_test

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
)

// safeBuffer is a concurrency-safe byte buffer for log capture.
type safeBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// quotaMetricsRouter wires the full stack with a recorder (for /metrics) and
// a quota gate whose ledger is independent of the store.
func quotaMetricsRouter(t *testing.T, fake *fakeModel, gate *conversation.QuotaGate, logSink *safeBuffer) http.Handler {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	assistant, err := agent.New(context.Background(), fake, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(logSink, nil))
	service, err := conversation.New(st, assistant, logger)
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	if gate != nil {
		service.SetQuotaGate(gate)
	}
	prices, err := telemetry.NewPriceTable("CNY", "v1", []telemetry.PriceEntry{{
		Name: "test-model", InputCacheHit: 0.025, InputCacheMiss: 0.15, Output: 0.6,
	}})
	if err != nil {
		t.Fatalf("build price table: %v", err)
	}
	recorder, err := telemetry.New(context.Background(), telemetry.Config{
		ServiceName: "test-agent",
		ModelName:   "test-model",
		Prices:      prices,
	}, st, logger)
	if err != nil {
		t.Fatalf("build telemetry: %v", err)
	}
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })

	return httpx.NewRouter(httpx.Deps{
		Chat:      service,
		Sessions:  service,
		Logger:    logger,
		Recorder:  recorder,
		Telemetry: st,
		Build:     dto.BuildInfo{Version: "test"},
	})
}

func overLimitGate(logger *slog.Logger) *conversation.QuotaGate {
	return conversation.NewQuotaGate(conversation.QuotaOptions{
		TokenLimit: 100,
		Period:     "daily",
		Usage: func(ctx context.Context, from, to time.Time) (store.UsageTotals, error) {
			return store.UsageTotals{TotalTokens: 200, ModelCalls: 1}, nil
		},
		Logger: logger,
	})
}

func TestQuotaRejectionIncrementsMetric(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	handler := quotaMetricsRouter(t, fake, overLimitGate(nil), &safeBuffer{})

	rec := postChat(t, handler, `{"content":"你好"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d", rec.Code)
	}

	body := scrapeMetrics(t, handler)
	requireMetricValue(t, body, `quota_rejected_total{scope="global"}`, "1")
}

func TestQuotaRejectionLogsDetails(t *testing.T) {
	var logs safeBuffer
	fake := &fakeModel{reply: "ok"}
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	handler := quotaMetricsRouter(t, fake, overLimitGate(logger), &logs)

	postChat(t, handler, `{"content":"你好"}`, nil)

	text := logs.String()
	for _, want := range []string{"quota exceeded", "global", "daily", "200", "100"} {
		if !strings.Contains(text, want) {
			t.Fatalf("log %q lacks %q", text, want)
		}
	}
}
