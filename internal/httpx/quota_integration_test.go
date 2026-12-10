package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
)

// newQuotaTestRouter wires the full stack the way main.go does: one store, one
// conversation service with a quota gate installed, one router. The gate's
// ledger is the real store, so tests seed model_calls to trigger rejections.
func newQuotaTestRouter(t *testing.T, chatModel *fakeModel, gate *conversation.QuotaGate) (http.Handler, *store.Store) {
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

	assistant, err := agent.New(context.Background(), chatModel, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	if gate != nil {
		service.SetQuotaGate(gate)
	}
	handler, _ := httpx.NewRouter(httpx.Deps{
		Chat:         service,
		Sessions:     service,
		Logger:       testLogger(),
		Build:        dto.BuildInfo{Version: "test"},
		MaxBodyBytes: 1 << 20,
		Telemetry:    st,
	})
	return handler, st
}

func quotaLedgerFunc(st *store.Store) func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
	return func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
		return st.SumModelCallUsage(ctx, store.SumQuery{UserID: userID, From: from, To: to})
	}
}

func seedQuotaUsage(t *testing.T, st *store.Store, sessionID string, started time.Time, tokens int64, costMicros *int64) {
	t.Helper()
	call := store.ModelCall{
		ID:               "q-" + sessionID + "-" + started.Format("150405.000000000"),
		TraceID:          "trace-" + sessionID,
		TurnID:           "turn-" + sessionID,
		SessionID:        sessionID,
		UserID:           conversation.DemoUserID,
		Agent:            "compose",
		Model:            "test-model",
		PromptTokens:     int(tokens) * 6 / 10,
		CompletionTokens: int(tokens) * 4 / 10,
		TotalTokens:      int(tokens),
		Status:           "ok",
		StartedAt:        started,
		DurationMS:       10,
	}
	if costMicros != nil {
		call.CostMicros = costMicros
		call.Currency = "CNY"
		call.PriceVersion = "v1"
	}
	if err := st.SaveTelemetry(context.Background(), []store.ModelCall{call}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
}

type quotaEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	TraceID string          `json:"trace_id"`
}

// quotaData mirrors dto.QuotaStatus for decoding.
type quotaData struct {
	Enabled         bool       `json:"enabled"`
	Period          string     `json:"period"`
	TokenLimit      int64      `json:"token_limit"`
	CostLimitMicros int64      `json:"cost_limit_micros"`
	Observed        quotaTotal `json:"observed"`
	Remaining       quotaTotal `json:"remaining"`
	ResetAt         *time.Time `json:"reset_at"`
}

type quotaTotal struct {
	Tokens     int64 `json:"tokens"`
	CostMicros int64 `json:"cost_micros"`
	ModelCalls int64 `json:"model_calls"`
}

// quotaPayload is the quota object inside a rejection envelope's data. Its
// dimensions reuse the same shape as /api/quota's totals plus the limit.
type quotaPayload struct {
	Scope   string          `json:"scope"`
	Period  string          `json:"period"`
	Token   *quotaDimension `json:"token,omitempty"`
	Cost    *quotaDimension `json:"cost,omitempty"`
	ResetAt *time.Time      `json:"reset_at,omitempty"`
}

type quotaDimension struct {
	Limit    int64 `json:"limit"`
	Observed int64 `json:"observed"`
}

func getQuota(t *testing.T, handler http.Handler) quotaEnvelope {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/quota", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	var envelope quotaEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode quota response %q: %v", rec.Body.String(), err)
	}
	return envelope
}

func decodeQuotaData(t *testing.T, envelope quotaEnvelope) quotaData {
	t.Helper()
	var data quotaData
	if err := json.Unmarshal(envelope.Data, &data); err != nil {
		t.Fatalf("decode quota data %q: %v", string(envelope.Data), err)
	}
	return data
}

func postChatEnvelope(t *testing.T, handler http.Handler, body string) quotaEnvelope {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	var envelope quotaEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return envelope
}

func overLimitRouter(t *testing.T, fake *fakeModel, tokens int64, limit int64, period string) (http.Handler, *store.Store) {
	t.Helper()
	handler, st := newQuotaTestRouter(t, fake, nil)
	base := time.Now().Add(-time.Hour)
	seedQuotaUsage(t, st, "s1", base, tokens, nil)
	gate := conversation.NewQuotaGate(conversation.QuotaOptions{
		TokenLimit: limit,
		Period:     period,
		Usage:      quotaLedgerFunc(st),
	})
	handler, _ = newQuotaTestRouter(t, fake, gate)
	return handler, st
}

func TestQuotaStatusDisabledByDefault(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	handler, _ := newQuotaTestRouter(t, fake, nil)
	envelope := getQuota(t, handler)
	if envelope.Code != dto.CodeOK {
		t.Fatalf("code = %d, want 0", envelope.Code)
	}
	data := decodeQuotaData(t, envelope)
	if data.Enabled {
		t.Fatalf("data = %+v, want enabled=false", data)
	}
	if data.Period != "" || data.TokenLimit != 0 || data.Observed.Tokens != 0 {
		t.Fatalf("disabled data = %+v, want bare {enabled:false}", data)
	}
}

func TestQuotaStatusEnabledWithUsage(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	// Create the first router and store to seed the data
	tempDir := t.TempDir()
	st, err := store.Open(filepath.Join(tempDir, "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	// Seed the quota data to the store
	base := time.Now().UTC().Add(-time.Hour)
	seedQuotaUsage(t, st, "s1", base, 2000, nil)
	cost := int64(500)
	seedQuotaUsage(t, st, "s1", base.Add(time.Minute), 1000, &cost)

	// Now create the gate with the callback pointing to the same store
	gate := conversation.NewQuotaGate(conversation.QuotaOptions{
		TokenLimit:      10000,
		CostLimitMicros: 2000,
		Period:          "daily",
		Usage:           quotaLedgerFunc(st),
	})
	// Create the router with the gate using the same store
	handler, _ := newQuotaTestRouter(t, fake, gate)
	// But we need to update the gate to use the right store callback
	// Actually, let's re-create the service with the same store
	assistant, err := agent.New(context.Background(), fake, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	service.SetQuotaGate(gate)
	handler, _ = httpx.NewRouter(httpx.Deps{
		Chat:         service,
		Sessions:     service,
		Logger:       testLogger(),
		Build:        dto.BuildInfo{Version: "test"},
		MaxBodyBytes: 1 << 20,
		Telemetry:    st,
	})

	data := decodeQuotaData(t, getQuota(t, handler))
	if !data.Enabled || data.Period != "daily" {
		t.Fatalf("data = %+v", data)
	}
	if data.TokenLimit != 10000 || data.CostLimitMicros != 2000 {
		t.Fatalf("limits = %+v", data)
	}
	if data.Observed.Tokens != 3000 || data.Observed.CostMicros != 500 || data.Observed.ModelCalls != 2 {
		t.Fatalf("observed = %+v", data.Observed)
	}
	if data.Remaining.Tokens != 7000 || data.Remaining.CostMicros != 1500 {
		t.Fatalf("remaining = %+v", data.Remaining)
	}
	if data.ResetAt == nil {
		t.Fatal("daily period must carry reset_at")
	}
	now := time.Now()
	wantReset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	if !data.ResetAt.Equal(wantReset) {
		t.Fatalf("reset_at = %v, want %v", data.ResetAt, wantReset)
	}
}

func TestChatRejectionCarriesQuotaEnvelope(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	handler, _ := overLimitRouter(t, fake, 2000, 1500, "none")

	envelope := postChatEnvelope(t, handler, `{"content":"你好"}`)
	if envelope.Code != dto.CodeTooManyRequests {
		t.Fatalf("code = %d, want 429 (message %q)", envelope.Code, envelope.Message)
	}
	var payload quotaPayload
	if err := json.Unmarshal(envelope.Data, &payload); err != nil {
		t.Fatalf("decode quota payload %q: %v", string(envelope.Data), err)
	}
	if payload.Scope != "user" || payload.Period != "none" {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.Token == nil || payload.Token.Limit != 1500 || payload.Token.Observed != 2000 {
		t.Fatalf("token = %+v", payload.Token)
	}
	if fake.calls != 0 {
		t.Fatalf("model called %d times, want 0 (rejected before model)", fake.calls)
	}
}

func TestChatRejectionMessageMentionsLimits(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	handler, _ := overLimitRouter(t, fake, 2000, 1500, "none")

	envelope := postChatEnvelope(t, handler, `{"content":"你好"}`)
	for _, want := range []string{"1500", "2000"} {
		if !strings.Contains(envelope.Message, want) {
			t.Fatalf("message %q lacks %q", envelope.Message, want)
		}
	}
}

func TestStreamRejectionEmitsQuotaErrorEvent(t *testing.T) {
	fake := &fakeModel{reply: "ok"}
	handler, _ := overLimitRouter(t, fake, 2000, 1500, "none")

	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(`{"content":"你好"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("stream body lacks error event: %s", body)
	}
	if !strings.Contains(body, `"quota"`) {
		t.Fatalf("stream error event lacks quota object: %s", body)
	}
	if fake.calls != 0 {
		t.Fatalf("model called %d times, want 0", fake.calls)
	}
}
