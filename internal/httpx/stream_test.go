package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/conversation"
)

func newTestStreamWriter(t *testing.T) (*streamWriter, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	sse, err := newSSEWriter(context)
	if err != nil {
		t.Fatalf("new SSE writer: %v", err)
	}
	return &streamWriter{sse: sse, started: make(chan struct{})}, recorder
}

func TestStreamWriterRejectsEmitAfterDone(t *testing.T) {
	stream, recorder := newTestStreamWriter(t)

	if err := stream.emit(conversation.StreamEvent{Type: conversation.EventReady, Status: "connected"}); err != nil {
		t.Fatalf("emit ready: %v", err)
	}
	select {
	case <-stream.started:
	default:
		t.Fatal("started channel was not closed after the first event")
	}

	if err := stream.emit(conversation.StreamEvent{Type: conversation.EventDone, MessageID: "message-1"}); err != nil {
		t.Fatalf("emit done: %v", err)
	}
	if err := stream.emit(conversation.StreamEvent{Type: conversation.EventDelta, Content: "late delta"}); err == nil {
		t.Fatal("emit after done succeeded, want an error")
	}
	if err := stream.heartbeat(); err != nil {
		t.Fatalf("heartbeat after done: %v", err)
	}

	body := recorder.Body.String()
	if strings.Contains(body, "late delta") {
		t.Fatalf("late delta was written: %s", body)
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("done event missing: %s", body)
	}
}

func TestStreamWriterConcurrentHeartbeatAndEmit(t *testing.T) {
	stream, recorder := newTestStreamWriter(t)
	if err := stream.emit(conversation.StreamEvent{Type: conversation.EventReady, Status: "connected"}); err != nil {
		t.Fatalf("emit ready: %v", err)
	}

	const workers = 8
	var wait sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wait.Add(2)
		go func(index int) {
			defer wait.Done()
			errs <- stream.emit(conversation.StreamEvent{
				Type:    conversation.EventDelta,
				Content: fmt.Sprintf("chunk-%d", index),
			})
		}(i)
		go func() {
			defer wait.Done()
			errs <- stream.heartbeat()
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent write: %v", err)
		}
	}
	if err := stream.emit(conversation.StreamEvent{Type: conversation.EventDone, MessageID: "message-1"}); err != nil {
		t.Fatalf("emit done: %v", err)
	}

	body := recorder.Body.String()
	if !strings.Contains(body, "event: delta") {
		t.Fatalf("delta events missing: %s", body)
	}
	doneIndex := strings.LastIndex(body, "event: done")
	if doneIndex < 0 {
		t.Fatalf("done event missing: %s", body)
	}
	if strings.Contains(body[doneIndex+len("event: done"):], "event: ") {
		t.Fatalf("done was not the last event: %s", body)
	}
}
