package httpx_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"eino-agent/internal/conversation"
	"eino-agent/internal/store"
)

func createSession(t *testing.T, st *store.Store, userID string) *store.Session {
	t.Helper()
	session, err := st.CreateSession(context.Background(), userID, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return session
}

func TestChatStreamRejectsTooLongContent(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	body := fmt.Sprintf(`{"content":%q}`, strings.Repeat("a", 32769))
	events := parseSSE(t, postStream(t, handler, body).Body.String())
	if len(events) != 2 || events[0].Type != "ready" || events[1].Type != "error" || events[1].Code != 400 {
		t.Fatalf("events = %+v, want ready then error 400", events)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatStreamRejectsOversizedBody(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	body := fmt.Sprintf(`{"content":%q}`, strings.Repeat("a", (1<<20)+1))
	events := parseSSE(t, postStream(t, handler, body).Body.String())
	if len(events) != 1 || events[0].Type != "error" || events[0].Code != 400 {
		t.Fatalf("events = %+v, want one error 400", events)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatStreamRejectsUnknownSession(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	events := parseSSE(t, postStream(t, handler, `{"session_id":"missing","content":"hello"}`).Body.String())
	if len(events) != 2 || events[0].Type != "ready" || events[1].Type != "error" || events[1].Code != 400 {
		t.Fatalf("events = %+v, want ready then error 400", events)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatStreamRejectsForeignSession(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)
	foreign := createSession(t, st, "other-user")

	body := fmt.Sprintf(`{"session_id":%q,"content":"hello"}`, foreign.ID)
	events := parseSSE(t, postStream(t, handler, body).Body.String())
	if len(events) != 2 || events[0].Type != "ready" || events[1].Type != "error" || events[1].Code != 403 {
		t.Fatalf("events = %+v, want ready then error 403", events)
	}
	messages, err := st.ListMessages(context.Background(), foreign.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("foreign session messages = %+v, want none", messages)
	}
}

func TestChatStreamEmptyModelResponse(t *testing.T) {
	fake := &fakeModel{reply: ""}
	handler, st := newTestRouter(t, fake)

	events := parseSSE(t, postStream(t, handler, `{"content":"hello"}`).Body.String())
	if len(events) != 5 || events[0].Type != "ready" || events[1].Type != "session" ||
		events[2].Type != "progress" || events[3].Type != "progress" ||
		events[4].Type != "error" || events[4].Code != 500 {
		t.Fatalf("events = %+v, want ready, session, two progress, error 500", events)
	}

	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("session count = %d, want 1", len(sessions))
	}
	messages, err := st.ListMessages(context.Background(), sessions[0].ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want exactly one user message", messages)
	}
}

func TestChatStreamMidStreamErrorKeepsUserMessage(t *testing.T) {
	fake := &fakeModel{
		reply:        "partial answer",
		streamMidErr: errors.New("stream broke"),
	}
	handler, st := newTestRouter(t, fake)

	events := parseSSE(t, postStream(t, handler, `{"content":"hello"}`).Body.String())
	var sawDelta, sawDone bool
	var errEvent sseEvent
	for _, event := range events {
		switch event.Type {
		case "delta":
			sawDelta = true
		case "done":
			sawDone = true
		case "error":
			errEvent = event
		}
	}
	if !sawDelta {
		t.Fatalf("events = %+v, want at least one delta before the error", events)
	}
	if sawDone {
		t.Fatalf("events = %+v, must not send done after an error", events)
	}
	if errEvent.Code != 500 || errEvent.Message == "" {
		t.Fatalf("error event = %+v, want code 500 and a message", errEvent)
	}
	if strings.Contains(errEvent.Message, "stream broke") {
		t.Fatalf("error event leaked the upstream error: %+v", errEvent)
	}

	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("session count = %d, want 1", len(sessions))
	}
	messages, err := st.ListMessages(context.Background(), sessions[0].ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want exactly one user message", messages)
	}
}

func TestChatStreamReusesExistingSession(t *testing.T) {
	fake := &fakeModel{reply: "reply"}
	handler, st := newTestRouter(t, fake)
	session := createSession(t, st, conversation.DemoUserID)

	body := fmt.Sprintf(`{"session_id":%q,"content":"follow up"}`, session.ID)
	events := parseSSE(t, postStream(t, handler, body).Body.String())
	if len(events) < 4 || events[1].Type != "session" || events[1].SessionID != session.ID {
		t.Fatalf("events = %+v, want session %q", events, session.ID)
	}

	messages, err := st.ListMessages(context.Background(), session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 || messages[0].Role != store.RoleUser || messages[1].Role != store.RoleAssistant {
		t.Fatalf("messages = %+v, want user then assistant", messages)
	}
	if len(fake.got) != 2 || fake.got[0].Role != "system" || fake.got[1].Content != "follow up" {
		t.Fatalf("model input = %+v, want system prompt and only the current user turn", fake.got)
	}
}

func TestChatStreamSurvivesServerWriteTimeout(t *testing.T) {
	gate := make(chan struct{})
	var closeGate sync.Once
	closeGateFn := func() { closeGate.Do(func() { close(gate) }) }
	defer closeGateFn()

	fake := &fakeModel{reply: strings.Repeat("a", 40), streamGate: gate}
	handler, _ := newTestRouterWithHeartbeat(t, fake, 20*time.Millisecond)

	server := httptest.NewUnstartedServer(handler)
	server.Config.WriteTimeout = 150 * time.Millisecond
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/chat/stream", strings.NewReader(`{"content":"hello"}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer response.Body.Close()

	type readResult struct {
		event sseEvent
		err   error
	}
	reads := make(chan readResult, 100)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(reads)
		reader := bufio.NewReader(response.Body)
		for {
			event, err := readSSEEvent(reader)
			select {
			case reads <- readResult{event: event, err: err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	start := time.Now()
	sawLateHeartbeat := false
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out; late heartbeat=%v", sawLateHeartbeat)
		case result, ok := <-reads:
			if !ok {
				t.Fatal("stream closed before done")
			}
			if result.err != nil {
				t.Fatalf("read SSE event: %v", result.err)
			}
			switch result.event.Type {
			case "ready":
				if result.event.Status == "heartbeat" && time.Since(start) > 250*time.Millisecond {
					sawLateHeartbeat = true
					closeGateFn()
				}
			case "error":
				t.Fatalf("unexpected error event: %+v", result.event)
			case "done":
				if !sawLateHeartbeat {
					t.Fatal("stream finished before the write timeout window was exercised")
				}
				return
			}
		}
	}
}
