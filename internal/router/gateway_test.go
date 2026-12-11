package router

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// postEvent sends one signed delivery to the gateway handler.
func postEvent(t *testing.T, handler http.Handler, channel, signature string, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/events/"+channel, strings.NewReader(body))
	if signature != "" {
		request.Header.Set(imSignatureHeader, signature)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// decodeEnvelope parses the gateway response envelope.
func decodeEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) envelope {
	t.Helper()
	var payload envelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return payload
}

func TestGatewayAcceptsSignedEvent(t *testing.T) {
	const secret = "im-secret"
	dispatcher := &fakeDispatcher{}
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: secret}},
		Dispatcher: dispatcher,
	})

	body := `{"id":"evt-gw","sender":"alice","title":"panic","text":"index out of range"}`
	recorder := postEvent(t, router.Handler(), "im", signMessage(secret, []byte(body)), body)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	payload := decodeEnvelope(t, recorder)
	if payload.Code != 0 || payload.Message != "ok" {
		t.Fatalf("envelope = %+v, want code 0 / ok", payload)
	}

	// Re-decode the data into its concrete shape; envelope.Data is `any`.
	raw, err := json.Marshal(payload.Data)
	if err != nil {
		t.Fatalf("re-encode data: %v", err)
	}
	var data eventData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if len(data.TaskIDs) != 1 || data.Duplicate {
		t.Fatalf("data = %+v, want one task and duplicate=false", data)
	}
	if got := len(dispatcher.recorded()); got != 1 {
		t.Fatalf("dispatched %d tasks, want 1", got)
	}
}

func TestGatewayReportsDuplicate(t *testing.T) {
	const secret = "im-secret"
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: secret}},
		Dispatcher: &fakeDispatcher{},
	})
	body := `{"id":"evt-dup-gw","sender":"alice","title":"t","text":"b"}`
	signature := signMessage(secret, []byte(body))

	first := postEvent(t, router.Handler(), "im", signature, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d", first.Code)
	}
	second := postEvent(t, router.Handler(), "im", signature, body)
	if second.Code != http.StatusOK {
		t.Fatalf("second status = %d", second.Code)
	}

	raw, err := json.Marshal(decodeEnvelope(t, second).Data)
	if err != nil {
		t.Fatalf("re-encode data: %v", err)
	}
	var data eventData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if !data.Duplicate {
		t.Fatalf("second delivery data = %+v, want duplicate=true", data)
	}
	if len(data.TaskIDs) != 0 {
		t.Fatalf("duplicate task ids = %v, want none", data.TaskIDs)
	}
}

func TestGatewayRejectsBadSignature(t *testing.T) {
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: "im-secret"}},
		Dispatcher: &fakeDispatcher{},
	})
	body := `{"id":"evt-bad","sender":"alice","title":"t","text":"b"}`

	recorder := postEvent(t, router.Handler(), "im", "not-the-signature", body)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}

	// No signature at all is rejected the same way.
	recorder = postEvent(t, router.Handler(), "im", "", body)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned status = %d, want 401", recorder.Code)
	}
}

func TestGatewayUnknownChannel(t *testing.T) {
	router := New(RouterOptions{Dispatcher: &fakeDispatcher{}})
	recorder := postEvent(t, router.Handler(), "carrier-pigeon", "sig", `{}`)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
}

func TestGatewayRejectsGet(t *testing.T) {
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: "s"}},
		Dispatcher: &fakeDispatcher{},
	})
	request := httptest.NewRequest(http.MethodGet, "/api/events/im", nil)
	recorder := httptest.NewRecorder()
	router.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", recorder.Code)
	}
}

func TestGatewayMapsParseFailureToBadRequest(t *testing.T) {
	const secret = "s"
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: secret}},
		Dispatcher: &fakeDispatcher{},
	})
	body := `{not json`
	recorder := postEvent(t, router.Handler(), "im", signMessage(secret, []byte(body)), body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
}

func TestRouterPassesSnapshotToAgent(t *testing.T) {
	captured := make(chan string, 1)
	agent := agentFunc(func(_ context.Context, snapshot string, ev ChannelEvent) ([]Task, error) {
		captured <- snapshot
		return []Task{{Kind: KindReview, Instruction: "x"}}, nil
	})
	router := New(RouterOptions{Dispatcher: &fakeDispatcher{}, Agent: agent})
	router.Context().AddNote("operator note")

	if _, err := router.Handle(context.Background(), ChannelEvent{ID: "evt-a", Channel: "im", Body: "b"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	select {
	case snapshot := <-captured:
		if !strings.Contains(snapshot, "operator note") {
			t.Fatalf("agent snapshot missing the note:\n%s", snapshot)
		}
	default:
		t.Fatal("agent was never called")
	}
}

// agentFunc adapts a function to RouterAgent.
type agentFunc func(ctx context.Context, snapshot string, ev ChannelEvent) ([]Task, error)

func (f agentFunc) Decide(ctx context.Context, snapshot string, ev ChannelEvent) ([]Task, error) {
	return f(ctx, snapshot, ev)
}

// TestGatewayReportsFilteredEvent: a screened-out delivery is a successful
// delivery that produced no work, so the sender must see 200 with an explicit
// reason instead of guessing why task_ids is empty.
func TestGatewayReportsFilteredEvent(t *testing.T) {
	const secret = "im-secret"
	dispatcher := &fakeDispatcher{}
	router := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: secret}},
		Dispatcher: dispatcher,
		Filter:     RuleFilter{MentionNames: []string{"vetta"}},
	})

	body := `{"id":"evt-noise","sender":"bob","title":"","text":"+1"}`
	recorder := postEvent(t, router.Handler(), "im", signMessage(secret, []byte(body)), body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a filtered delivery", recorder.Code)
	}
	payload := decodeEnvelope(t, recorder)
	data, ok := payload.Data.(map[string]any)
	if !ok {
		t.Fatalf("data = %#v, want an object", payload.Data)
	}
	if filtered, _ := data["filtered"].(bool); !filtered {
		t.Fatalf("filtered = %#v, want true (%s)", data["filtered"], recorder.Body.String())
	}
	if reason, _ := data["reason"].(string); reason == "" {
		t.Fatal("filtered response carries no reason")
	}
	if got := len(dispatcher.recorded()); got != 0 {
		t.Fatalf("a filtered delivery dispatched %d task(s)", got)
	}
}

// newAsyncGateway builds a router with an intake and returns both handlers.
func newAsyncGateway(t *testing.T, secret string, worker int) (*Router, http.Handler, http.Handler) {
	t.Helper()
	rt := New(RouterOptions{
		Channels:   []Channel{&IMChannel{Secret: secret}},
		Dispatcher: &fakeDispatcher{},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	intake := NewIntake(rt, IntakeOptions{Workers: worker, QueueSize: 8})
	rt.SetIntake(intake)
	t.Cleanup(intake.Close)
	return rt, rt.Handler(), rt.StatusHandler()
}

// TestGatewayAcceptsAsynchronously: the reply is 202 with a job handle, not 200
// with the decision. That is what removes the decision from the request path.
func TestGatewayAcceptsAsynchronously(t *testing.T) {
	const secret = "im-secret"
	_, gateway, status := newAsyncGateway(t, secret, 1)

	body := `{"id":"evt-async","sender":"alice","title":"panic","text":"index out of range"}`
	recorder := postEvent(t, gateway, "im", signMessage(secret, []byte(body)), body)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Location"); got == "" {
		t.Fatal("202 has no Location header")
	}

	var accepted struct {
		Data struct {
			JobID     string `json:"job_id"`
			State     string `json:"state"`
			StatusURL string `json:"status_url"`
			StreamURL string `json:"stream_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &accepted); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	if accepted.Data.JobID == "" || accepted.Data.StatusURL == "" || accepted.Data.StreamURL == "" {
		t.Fatalf("incomplete 202 payload: %s", recorder.Body.String())
	}
	if accepted.Data.State != string(JobPending) {
		t.Fatalf("state = %q, want pending", accepted.Data.State)
	}

	// Poll to a terminal state.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		request := httptest.NewRequest(http.MethodGet, accepted.Data.StatusURL, nil)
		response := httptest.NewRecorder()
		status.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("status endpoint returned %d", response.Code)
		}
		var view struct {
			Data struct {
				State   string   `json:"state"`
				TaskIDs []string `json:"task_ids"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode status %q: %v", response.Body.String(), err)
		}
		if view.Data.State == string(JobSucceeded) {
			if len(view.Data.TaskIDs) != 1 {
				t.Fatalf("task ids = %v, want one", view.Data.TaskIDs)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("job never reached a terminal state")
}

// TestGatewayStatusUnknownJob: an unknown id is a 404, not an empty 200.
func TestGatewayStatusUnknownJob(t *testing.T) {
	_, _, status := newAsyncGateway(t, "s", 1)
	request := httptest.NewRequest(http.MethodGet, "/api/events/jobs/job-doesnotexist", nil)
	recorder := httptest.NewRecorder()
	status.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
}

// TestGatewayRejectsInvalidInputBeforeQueueing: a delivery that will never succeed
// must fail synchronously, so the queue is not a graveyard of invalid work.
func TestGatewayRejectsInvalidInputBeforeQueueing(t *testing.T) {
	const secret = "im-secret"
	rt, gateway, _ := newAsyncGateway(t, secret, 1)

	// Wrong signature.
	body := `{"id":"bad","sender":"alice","text":"panic"}`
	bad := postEvent(t, gateway, "im", signMessage("wrong-secret", []byte(body)), body)
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d, want 401", bad.Code)
	}
	if bad.Header().Get("Location") != "" {
		t.Fatal("a rejected delivery was given a job location")
	}

	// Valid signature, invalid payload.
	broken := `{"id":`
	bad = postEvent(t, gateway, "im", signMessage(secret, []byte(broken)), broken)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad payload status = %d, want 400", bad.Code)
	}
	if bad.Header().Get("Location") != "" {
		t.Fatal("an invalid payload was given a job location")
	}

	// Neither attempt may have created a job.
	if intake := rt.Intake(); intake != nil {
		if _, found := intake.Job("bad"); found {
			t.Fatal("a rejected delivery created a job")
		}
	}
}

// TestGatewayStreamPushesTerminalState: the SSE surface carries the state changes,
// so an interactive channel can show progress without polling.
func TestGatewayStreamPushesTerminalState(t *testing.T) {
	const secret = "im-secret"
	_, gateway, status := newAsyncGateway(t, secret, 1)

	body := `{"id":"evt-stream","sender":"alice","title":"panic","text":"index out of range"}`
	accepted := postEvent(t, gateway, "im", signMessage(secret, []byte(body)), body)
	var payload struct {
		Data struct {
			JobID string `json:"job_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", accepted.Body.String(), err)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/events/jobs/"+payload.Data.JobID+"/stream", nil)
	response := httptest.NewRecorder()
	status.ServeHTTP(response, request)

	stream := response.Body.String()
	if !strings.Contains(stream, "event: state") {
		t.Fatalf("stream carries no state events: %q", stream)
	}
	if !strings.Contains(stream, string(JobSucceeded)) {
		t.Fatalf("stream never reported success: %q", stream)
	}
}
