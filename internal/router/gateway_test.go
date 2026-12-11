package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
