package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/agent"
	"eino-agent/internal/auth"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
)

func newIsolationRouter(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	assistant, err := agent.New(context.Background(), &historyModel{}, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	verifier, err := auth.NewVerifier(authTestSecret)
	if err != nil {
		t.Fatalf("build verifier: %v", err)
	}
	h, _ := httpx.NewRouter(httpx.Deps{
		Sessions:  service,
		Telemetry: st,
		Logger:    testLogger(),
		Auth:      verifier,
		Build:     dto.BuildInfo{Version: "test-version"},
	})
	return h, st
}

func seedUserCall(t *testing.T, st *store.Store, id, userID, sessionID string, started time.Time, tokens int) {
	t.Helper()
	call := store.ModelCall{
		ID:           id,
		TraceID:      "trace-" + id,
		TurnID:       "turn-" + id,
		SessionID:    sessionID,
		UserID:       userID,
		Agent:        "compose",
		Model:        "test-model",
		PromptTokens: tokens,
		TotalTokens:  tokens,
		Status:       "ok",
		StartedAt:    started,
		DurationMS:   10,
	}
	if err := st.SaveTelemetry(context.Background(), []store.ModelCall{call}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
}

func TestCostSummaryScopesToUser(t *testing.T) {
	handler, st := newIsolationRouter(t)
	base := time.Now().UTC().Add(-time.Hour)

	seedUserCall(t, st, "a-1", "user-a", "session-a", base, 100)
	seedUserCall(t, st, "b-1", "user-b", "session-b", base, 200)
	seedUserCall(t, st, "b-2", "user-b", "session-b", base.Add(time.Minute), 300)

	tokenA := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))
	tokenB := signAuthToken(t, authTestSecret, "user-b", time.Now().Add(time.Hour))

	for _, tc := range []struct {
		token string
		want  int64
	}{
		{tokenA, 1},
		{tokenB, 2},
	} {
		_, response := getAuthAPI(t, handler, "/api/cost/summary", tc.token)
		if response.Code != 0 {
			t.Fatalf("cost summary code = %d: %s", response.Code, response.Message)
		}
		var summary dto.CostSummaryData
		if err := json.Unmarshal(response.Data, &summary); err != nil {
			t.Fatalf("decode cost summary: %v", err)
		}
		if summary.ModelCalls != tc.want {
			t.Fatalf("cost summary model calls = %d, want %d", summary.ModelCalls, tc.want)
		}
	}
}

func TestTracesAreScopedToTheirOwner(t *testing.T) {
	handler, st := newIsolationRouter(t)
	ctx := context.Background()
	sessionA, err := st.CreateSession(ctx, "user-a", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	const traceA = "11111111222233334444555555555555"
	base := time.Now().UTC().Add(-time.Hour)
	span := store.Span{
		ID:         "span-a",
		TraceID:    traceA,
		TurnID:     "turn-a",
		SessionID:  sessionA.ID,
		Name:       "turn",
		Kind:       "internal",
		Status:     "ok",
		StartedAt:  base,
		DurationMS: 10,
		Attributes: "{}",
	}
	if err := st.SaveTelemetry(ctx, nil, []store.Span{span}); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	seedUserCall(t, st, "a-1", "user-a", sessionA.ID, base, 100)

	tokenA := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))
	tokenB := signAuthToken(t, authTestSecret, "user-b", time.Now().Add(time.Hour))

	_, own := getAuthAPI(t, handler, "/api/traces?session_id="+sessionA.ID, tokenA)
	if own.Code != 0 {
		t.Fatalf("owner trace list code = %d: %s", own.Code, own.Message)
	}
	var list dto.TraceListData
	if err := json.Unmarshal(own.Data, &list); err != nil {
		t.Fatalf("decode trace list: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].TraceID != traceA {
		t.Fatalf("owner trace list = %+v", list.Items)
	}

	if _, denied := getAuthAPI(t, handler, "/api/traces?session_id="+sessionA.ID, tokenB); denied.Code != dto.CodeForbidden {
		t.Fatalf("cross-user trace list code = %d, want %d", denied.Code, dto.CodeForbidden)
	}
	if _, denied := getAuthAPI(t, handler, "/api/sessions/"+sessionA.ID+"/usage", tokenB); denied.Code != dto.CodeForbidden {
		t.Fatalf("cross-user session usage code = %d, want %d", denied.Code, dto.CodeForbidden)
	}

	if _, detail := getAuthAPI(t, handler, "/api/traces/"+traceA, tokenA); detail.Code != 0 {
		t.Fatalf("owner trace detail code = %d: %s", detail.Code, detail.Message)
	}
	_, hidden := getAuthAPI(t, handler, "/api/traces/"+traceA, tokenB)
	if hidden.Code != dto.CodeBadRequest || hidden.Message != "trace not found" {
		t.Fatalf("cross-user trace detail = code %d message %q, want 400 trace not found", hidden.Code, hidden.Message)
	}
}
