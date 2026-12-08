package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	workspacetool "eino-agent/internal/tool"
)

func scrapeMetrics(t *testing.T, handler http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d: %s", rec.Code, rec.Body.String())
	}
	if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain; version=0.0.4") {
		t.Fatalf("metrics content type = %q, want text/plain; version=0.0.4", contentType)
	}
	return rec.Body.String()
}

func requireMetricValue(t *testing.T, body, series, value string) {
	t.Helper()
	want := series + " " + value
	for _, line := range strings.Split(body, "\n") {
		if line == want {
			return
		}
	}
	t.Fatalf("metric %q missing\n%s", want, body)
}

func requireMetricSeries(t *testing.T, body, series string) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, series+" ") {
			return
		}
	}
	t.Fatalf("metric series %q missing\n%s", series, body)
}

func TestMetricsServeHTTPAndAgentSeries(t *testing.T) {
	fake := &fakeModel{reply: "metrics reply", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/version", nil))
	rec := postChatAs(t, handler, `{"content":"hello"}`, "11111111-2222-3333-4444-555555555555", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d: %s", rec.Code, rec.Body.String())
	}

	body := scrapeMetrics(t, handler)

	requireMetricValue(t, body, `http_requests_total{method="GET",route="/api/version",status="200"}`, "1")
	requireMetricValue(t, body, `http_requests_total{method="POST",route="/api/chat",status="200"}`, "1")
	requireMetricSeries(t, body, `http_request_duration_seconds_bucket{method="POST",route="/api/chat",le="0.05"}`)
	requireMetricValue(t, body, `agent_turns_total{status="ok"}`, "1")
	requireMetricSeries(t, body, `agent_turn_duration_seconds_bucket{le="0.05"}`)
	requireMetricValue(t, body, `model_calls_total{agent="compose",model="test-model",status="ok"}`, "1")
	requireMetricValue(t, body, `model_tokens_total{agent="compose",kind="prompt",model="test-model"}`, "1000")
	requireMetricValue(t, body, `model_tokens_total{agent="compose",kind="cached",model="test-model"}`, "400")
	requireMetricValue(t, body, `model_tokens_total{agent="compose",kind="completion",model="test-model"}`, "100")
	requireMetricSeries(t, body, `model_call_duration_seconds_bucket{agent="compose",model="test-model",le="0.05"}`)
	requireMetricValue(t, body, `cost_micros_total{agent="compose",model="test-model"}`, "160")
	requireMetricSeries(t, body, "go_goroutines")
	requireMetricSeries(t, body, "process_cpu_seconds_total")

	for _, label := range []string{"session_id=", "trace_id=", "user_id="} {
		if strings.Contains(body, label) {
			t.Fatalf("metrics carry high-cardinality label %q\n%s", label, body)
		}
	}
	for _, route := range []string{`route="/healthz"`, `route="/metrics"`} {
		if strings.Contains(body, route) {
			t.Fatalf("infrastructure route %s was counted\n%s", route, body)
		}
	}
}

func TestMetricsBoundMethodLabel(t *testing.T) {
	handler, _ := newTelemetryRouter(t, &fakeModel{reply: "unused"}, telemetryRouterSpec{})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("BREW", "/api/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched status = %d, want 404", rec.Code)
	}

	body := scrapeMetrics(t, handler)

	requireMetricValue(t, body, `http_requests_total{method="other",route="unmatched",status="404"}`, "1")
	if strings.Contains(body, `method="BREW"`) {
		t.Fatalf("metrics echo a client-controlled method\n%s", body)
	}
}

func TestMetricsRecordToolCallsAndRouteTemplates(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "README.md", "hello")
	tools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	fake := &scriptedModel{usage: schemaUsage(), steps: []*schema.Message{
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		schema.AssistantMessage("done", nil),
	}}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{root: root, tools: tools})

	if rec := postChatAs(t, handler, `{"content":"scan"}`, "22222222-3333-4444-5555-666666666666", ""); rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d: %s", rec.Code, rec.Body.String())
	}

	const missingSession = "33333333-4444-5555-6666-777777777777"
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/api/sessions/"+missingSession, nil))
	if missing.Code != http.StatusOK {
		t.Fatalf("session lookup status = %d, want 200", missing.Code)
	}

	body := scrapeMetrics(t, handler)

	requireMetricValue(t, body, `http_requests_total{method="GET",route="/api/sessions/:id",status="200"}`, "1")
	if strings.Contains(body, missingSession) {
		t.Fatalf("metrics contain a raw path parameter\n%s", body)
	}
	requireMetricValue(t, body, `tool_calls_total{name="project_scan",status="ok"}`, "1")
	requireMetricSeries(t, body, `tool_call_duration_seconds_bucket{name="project_scan",le="0.05"}`)
	requireMetricValue(t, body, `agent_turns_total{status="ok"}`, "1")
	requireMetricValue(t, body, `model_calls_total{agent="compose",model="test-model",status="ok"}`, "2")
	requireMetricValue(t, body, `model_tokens_total{agent="compose",kind="prompt",model="test-model"}`, "2000")
	requireMetricValue(t, body, `cost_micros_total{agent="compose",model="test-model"}`, "320")
}
