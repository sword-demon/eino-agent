package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/agent"
	"eino-agent/internal/config"
	"eino-agent/internal/router"
)

// echoModel is the smallest model that keeps agent construction valid: the
// wiring test never waits for a worker answer, it only proves the stack
// assembles and the gateway dispatches.
type echoModel struct{}

func (echoModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("ok", nil), nil
}

func (echoModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("ok", nil)}), nil
}

// signBody computes the HMAC-SHA256 hex digest the IM channel verifies.
func signBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestAssembleRouterDispatchesSignedEvent(t *testing.T) {
	const secret = "router-test-secret"
	handler, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 2,
		MaxAttempts: 1,
		IMSecret:    secret,
	}, routerTestLogger(), echoModel{}, nil)
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := []byte(`{"id":"evt-wire","sender":"alice","title":"panic on start","text":"index out of range"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/events/im", strings.NewReader(string(body)))
	request.Header.Set("X-IM-Signature", signBody(secret, body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			TaskIDs   []string `json:"task_ids"`
			Duplicate bool     `json:"duplicate"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	if payload.Code != 0 {
		t.Fatalf("code = %d, want 0", payload.Code)
	}
	if len(payload.Data.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want exactly one", payload.Data.TaskIDs)
	}
}

func TestAssembleRouterRejectsUnknownSecretChannel(t *testing.T) {
	// Only IM is configured; the other channels exist but must reject every
	// delivery rather than accept an unsigned one.
	handler, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:  true,
		IMSecret: "router-test-secret",
	}, routerTestLogger(), echoModel{}, nil)
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := []byte(`{"message_id":"m1","from":"a@example.com","subject":"s","text":"t"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/events/email", strings.NewReader(string(body)))
	request.Header.Set("X-Email-Signature", signBody("whatever", body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a channel without a secret", recorder.Code)
	}
}

// routerTestLogger discards logs; the wiring logs are informational only.
func routerTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestWorkerSubAgentsAreDistinctPerKind guards the worker layer's sub-agent
// integration: each task kind gets its own scout (so the ADK tool names never
// collide), every scout carries the read-only toolset it was given, and the
// guidance a worker sees names its own scouts rather than the interactive ones.
func TestWorkerSubAgentsAreDistinctPerKind(t *testing.T) {
	repro := workerSubAgents(router.KindRepro, nil)
	review := workerSubAgents(router.KindReview, nil)
	if len(repro) == 0 || len(review) == 0 {
		t.Fatalf("sub-agents per kind = %d/%d, want at least one each", len(repro), len(review))
	}
	if repro[0].Name == review[0].Name {
		t.Fatalf("both kinds use sub-agent %q; ADK tool names would collide", repro[0].Name)
	}
	for _, sub := range append(append([]agent.SubAgent(nil), repro...), review...) {
		if strings.TrimSpace(sub.Name) == "" || strings.TrimSpace(sub.Description) == "" ||
			strings.TrimSpace(sub.Instruction) == "" {
			t.Fatalf("incomplete sub-agent spec: %+v", sub)
		}
	}

	guidance := workerSubAgentGuidance(repro)
	if !strings.Contains(guidance, repro[0].Name) {
		t.Fatalf("guidance does not name the worker's own sub-agent: %q", guidance)
	}
	// The interactive sub-agents must not leak into a worker's prompt: the
	// worker does not have them, and naming them invites a call to a tool that
	// does not exist.
	for _, leaked := range []string{"repo_analyzer", "project_qa", "db_report"} {
		if strings.Contains(guidance, leaked) {
			t.Fatalf("worker guidance mentions %q, which the worker does not have", leaked)
		}
	}
	if got := workerSubAgentGuidance(nil); got != "" {
		t.Fatalf("guidance for no sub-agents = %q, want empty", got)
	}
}

// TestAssembleRouterDeliversResultBackToChannel exercises the whole loop end to
// end: signed webhook -> gateway -> router decision -> pool -> worker agent ->
// result sink -> router shared context -> notifier. Every hop in the result path
// is otherwise only covered by fakes on one side, so a dropped field in either
// adapter would go unnoticed.
func TestAssembleRouterDeliversResultBackToChannel(t *testing.T) {
	delivered := make(chan map[string]string, 4)
	notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case delivered <- payload:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer notify.Close()

	const secret = "router-test-secret"
	handler, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 2,
		MaxAttempts: 1,
		IMSecret:    secret,
		NotifyURL:   notify.URL,
	}, routerTestLogger(), echoModel{}, nil)
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := []byte(`{"id":"evt-loop","sender":"alice","title":"crash on boot","text":"panic: nil map"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/events/im", strings.NewReader(string(body)))
	request.Header.Set("X-IM-Signature", signBody(secret, body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}

	select {
	case payload := <-delivered:
		if payload["channel"] != "im" {
			t.Fatalf("notified channel = %q, want im", payload["channel"])
		}
		// The worker's answer must survive the two Task/Result conversions.
		if !strings.Contains(payload["text"], "ok") {
			t.Fatalf("notified text = %q, want the worker output", payload["text"])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the task result never reached the channel notifier")
	}
}
