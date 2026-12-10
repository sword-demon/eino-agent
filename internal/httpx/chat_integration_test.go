package httpx_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/gin-gonic/gin"

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
)

type fakeModel struct {
	reply        string
	usage        *schema.TokenUsage
	err          error
	streamErr    error
	streamMidErr error
	streamGate   <-chan struct{}
	ctxObserved  chan struct{}
	ctxOnce      sync.Once
	calls        int
	got          []*schema.Message
}

func (f *fakeModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	f.calls++
	f.got = append([]*schema.Message(nil), input...)
	if f.err != nil {
		return nil, f.err
	}
	message := schema.AssistantMessage(f.reply, nil)
	if f.usage != nil {
		message.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: f.usage}
	}
	return message, nil
}

func (f *fakeModel) Stream(ctx context.Context, input []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	f.calls++
	f.got = append([]*schema.Message(nil), input...)
	if f.streamErr != nil {
		return nil, f.streamErr
	}

	reader, writer := schema.Pipe[*schema.Message](4)
	go func() {
		defer writer.Close()
		for i, part := range streamChunks(f.reply, 4) {
			if writer.Send(schema.AssistantMessage(part, nil), nil) {
				return
			}
			if f.streamMidErr != nil && i == 1 {
				writer.Send(nil, f.streamMidErr)
				return
			}
		}
		if f.streamGate != nil {
			select {
			case <-f.streamGate:
			case <-ctx.Done():
				if f.ctxObserved != nil {
					f.ctxOnce.Do(func() { close(f.ctxObserved) })
				}
				return
			}
		}
		if f.usage != nil {
			last := schema.AssistantMessage("", nil)
			last.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: f.usage}
			writer.Send(last, nil)
		}
	}()
	return reader, nil
}

func streamChunks(reply string, size int) []string {
	if reply == "" {
		return nil
	}
	runes := []rune(reply)
	chunks := make([]string, 0, (len(runes)+size-1)/size)
	for start := 0; start < len(runes); start += size {
		end := start + size
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, string(runes[start:end]))
	}
	return chunks
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestRouter(t *testing.T, chatModel model.BaseModel[*schema.Message]) (http.Handler, *store.Store) {
	t.Helper()
	return newTestRouterWithHeartbeat(t, chatModel, 0)
}

func newTestRouterWithHeartbeat(t *testing.T, chatModel model.BaseModel[*schema.Message], heartbeat time.Duration, tools ...einoTool.BaseTool) (http.Handler, *store.Store) {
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

	assistant, err := agent.New(context.Background(), chatModel, "You are a test assistant.", 4, tools...)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	h, _ := httpx.NewRouter(httpx.Deps{
		Chat:     service,
		Sessions: service,
		Logger:   testLogger(),
		Build: dto.BuildInfo{
			Version: "test-version",
			Commit:  "test-commit",
			BuiltAt: "2026-12-07T00:00:00Z",
		},
		MaxBodyBytes: 1 << 20,
		SSEHeartbeat: heartbeat,
	})
	return h, st
}

type chatEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		SessionID string    `json:"session_id"`
		MessageID string    `json:"message_id"`
		Content   string    `json:"content"`
		Usage     dto.Usage `json:"usage"`
		Cost      dto.Cost  `json:"cost"`
	} `json:"data"`
	TraceID string `json:"trace_id"`
}

func postChat(t *testing.T, handler http.Handler, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) chatEnvelope {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	var envelope chatEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return envelope
}

func TestChatCreatesSessionAndPersistsMessages(t *testing.T) {
	fake := &fakeModel{reply: "fake reply"}
	handler, st := newTestRouter(t, fake)

	rec := postChat(t, handler, `{"content":"hello"}`, nil)
	envelope := decodeEnvelope(t, rec)
	if envelope.Code != 0 {
		t.Fatalf("code = %d, message = %q", envelope.Code, envelope.Message)
	}
	if envelope.Data.Content != "fake reply" {
		t.Fatalf("content = %q, want fake reply", envelope.Data.Content)
	}
	if envelope.Data.SessionID == "" || envelope.Data.MessageID == "" {
		t.Fatalf("session_id and message_id must be populated: %+v", envelope.Data)
	}
	if envelope.TraceID == "" {
		t.Fatal("trace_id must be populated")
	}

	messages, err := st.ListMessages(context.Background(), envelope.Data.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("message count = %d, want 2", len(messages))
	}
	if messages[0].Role != store.RoleUser || messages[0].Content != "hello" {
		t.Fatalf("first message = %+v, want user hello", messages[0])
	}
	if messages[1].Role != store.RoleAssistant || messages[1].Content != "fake reply" {
		t.Fatalf("second message = %+v, want assistant fake reply", messages[1])
	}
	if envelope.Data.MessageID != messages[1].ID {
		t.Fatalf("message_id = %q, want persisted assistant id %q", envelope.Data.MessageID, messages[1].ID)
	}

	session, err := st.GetSession(context.Background(), envelope.Data.SessionID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.UserID != "demo-user" {
		t.Fatalf("session user = %q, want demo-user", session.UserID)
	}

	var sawSystem, sawUser bool
	for _, message := range fake.got {
		if message.Role == schema.System && strings.Contains(message.Content, "test assistant") {
			sawSystem = true
		}
		if message.Role == schema.User && message.Content == "hello" {
			sawUser = true
		}
	}
	if !sawSystem || !sawUser {
		t.Fatalf("model input missing system prompt or user message: %+v", fake.got)
	}
}

func TestChatIdempotencyKeyReplaysTurn(t *testing.T) {
	fake := &fakeModel{reply: "fake reply"}
	handler, st := newTestRouter(t, fake)

	first := decodeEnvelope(t, postChat(t, handler, `{"content":"hello","idempotency_key":"key-1"}`, nil))
	if first.Code != 0 {
		t.Fatalf("first code = %d, message = %q", first.Code, first.Message)
	}
	second := decodeEnvelope(t, postChat(t, handler, `{"content":"hello","idempotency_key":"key-1"}`, nil))
	if second.Code != 0 {
		t.Fatalf("second code = %d, message = %q", second.Code, second.Message)
	}
	if second.Data.MessageID != first.Data.MessageID || second.Data.SessionID != first.Data.SessionID {
		t.Fatalf("replay data = %+v, want %+v", second.Data, first.Data)
	}
	if fake.calls != 1 {
		t.Fatalf("model calls = %d, want 1", fake.calls)
	}

	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	messages, err := st.ListMessages(context.Background(), first.Data.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(messages))
	}

	// The standard header is used when the JSON field is absent.
	headerFirst := decodeEnvelope(t, postChat(t, handler, `{"content":"from header"}`, map[string]string{"Idempotency-Key": "header-1"}))
	headerSecond := decodeEnvelope(t, postChat(t, handler, `{"content":"from header"}`, map[string]string{"Idempotency-Key": "header-1"}))
	if headerSecond.Data.MessageID != headerFirst.Data.MessageID {
		t.Fatalf("header replay message_id = %q, want %q", headerSecond.Data.MessageID, headerFirst.Data.MessageID)
	}
	if fake.calls != 2 {
		t.Fatalf("model calls after header replay = %d, want 2", fake.calls)
	}

	// Reusing a key for different content is a client error, not a second run.
	mismatch := decodeEnvelope(t, postChat(t, handler, `{"content":"different","idempotency_key":"key-1"}`, nil))
	if mismatch.Code != dto.CodeBadRequest {
		t.Fatalf("mismatch code = %d, want %d", mismatch.Code, dto.CodeBadRequest)
	}
	if fake.calls != 2 {
		t.Fatalf("model calls after mismatch = %d, want 2", fake.calls)
	}
}

func TestChatModelFailureKeepsUserMessageAndOmitsAssistantMessage(t *testing.T) {
	fake := &fakeModel{err: errors.New("upstream unavailable")}
	handler, st := newTestRouter(t, fake)

	rec := postChat(t, handler, `{"content":"hello"}`, nil)
	envelope := decodeEnvelope(t, rec)
	if envelope.Code != 500 {
		t.Fatalf("code = %d, want 500", envelope.Code)
	}
	if strings.Contains(rec.Body.String(), "upstream unavailable") {
		t.Fatal("response leaked the upstream error")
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

func TestChatRejectsEmptyContentWithoutCreatingSession(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	rec := postChat(t, handler, `{"content":"   "}`, nil)
	envelope := decodeEnvelope(t, rec)
	if envelope.Code != 400 {
		t.Fatalf("code = %d, want 400", envelope.Code)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatRejectsTooLongContent(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	body := fmt.Sprintf(`{"content":%q}`, strings.Repeat("a", 32769))
	envelope := decodeEnvelope(t, postChat(t, handler, body, nil))
	if envelope.Code != 400 {
		t.Fatalf("code = %d, want 400", envelope.Code)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatRejectsOversizedBody(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	body := fmt.Sprintf(`{"content":%q}`, strings.Repeat("a", (1<<20)+1))
	envelope := decodeEnvelope(t, postChat(t, handler, body, nil))
	if envelope.Code != 400 {
		t.Fatalf("code = %d, want 400", envelope.Code)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatReusesSessionAndSendsHistory(t *testing.T) {
	fake := &fakeModel{reply: "first"}
	handler, st := newTestRouter(t, fake)

	first := decodeEnvelope(t, postChat(t, handler, `{"content":"one"}`, nil))
	if first.Code != 0 {
		t.Fatalf("first code = %d", first.Code)
	}

	fake.reply = "second"
	second := decodeEnvelope(t, postChat(t, handler, fmt.Sprintf(`{"session_id":%q,"content":"two"}`, first.Data.SessionID), nil))
	if second.Code != 0 {
		t.Fatalf("second code = %d", second.Code)
	}
	if second.Data.SessionID != first.Data.SessionID {
		t.Fatalf("session id changed: %q -> %q", first.Data.SessionID, second.Data.SessionID)
	}

	messages, err := st.ListMessages(context.Background(), first.Data.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("message count = %d, want 4", len(messages))
	}
	if messages[2].Role != store.RoleUser || messages[2].Content != "two" {
		t.Fatalf("third message = %+v, want user two", messages[2])
	}

	var sawFirstUser, sawFirstAssistant, sawCurrentUser bool
	for _, message := range fake.got {
		switch {
		case message.Role == schema.User && message.Content == "one":
			sawFirstUser = true
		case message.Role == schema.Assistant && message.Content == "first":
			sawFirstAssistant = true
		case message.Role == schema.User && message.Content == "two":
			sawCurrentUser = true
		}
	}
	if !sawFirstUser || !sawFirstAssistant || !sawCurrentUser {
		t.Fatalf("model input missing history or current turn: %+v", fake.got)
	}
}

func TestChatRejectsUnknownSession(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	envelope := decodeEnvelope(t, postChat(t, handler, `{"session_id":"missing","content":"hello"}`, nil))
	if envelope.Code != 400 {
		t.Fatalf("code = %d, want 400", envelope.Code)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatRejectsForeignSession(t *testing.T) {
	fake := &fakeModel{reply: "unused"}
	handler, st := newTestRouter(t, fake)

	foreign, err := st.CreateSession(context.Background(), "other-user", "")
	if err != nil {
		t.Fatalf("create foreign session: %v", err)
	}
	envelope := decodeEnvelope(t, postChat(t, handler, fmt.Sprintf(`{"session_id":%q,"content":"hello"}`, foreign.ID), nil))
	if envelope.Code != 403 {
		t.Fatalf("code = %d, want 403", envelope.Code)
	}
	messages, err := st.ListMessages(context.Background(), foreign.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("foreign session messages = %+v, want none", messages)
	}
}

func TestChatRejectsInvalidJSON(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: "unused"})

	envelope := decodeEnvelope(t, postChat(t, handler, `not json`, nil))
	if envelope.Code != 400 {
		t.Fatalf("code = %d, want 400", envelope.Code)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatReturnsInternalErrorWhenServiceMissing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler, _ := httpx.NewRouter(httpx.Deps{Logger: testLogger(), Build: dto.BuildInfo{Version: "test-version"}})

	envelope := decodeEnvelope(t, postChat(t, handler, `{"content":"hello"}`, nil))
	if envelope.Code != 500 {
		t.Fatalf("code = %d, want 500", envelope.Code)
	}
}

func TestChatReturnsInternalErrorWhenModelReturnsEmptyResponse(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: ""})

	envelope := decodeEnvelope(t, postChat(t, handler, `{"content":"hello"}`, nil))
	if envelope.Code != 500 {
		t.Fatalf("code = %d, want 500", envelope.Code)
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

func TestHealthAndVersion(t *testing.T) {
	handler, _ := newTestRouter(t, &fakeModel{reply: "unused"})

	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", health.Code)
	}

	version := httptest.NewRecorder()
	handler.ServeHTTP(version, httptest.NewRequest(http.MethodGet, "/api/version", nil))
	var envelope struct {
		Code int           `json:"code"`
		Data dto.BuildInfo `json:"data"`
	}
	if err := json.Unmarshal(version.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode version: %v", err)
	}
	if envelope.Code != 0 {
		t.Fatalf("version code = %d, want 0", envelope.Code)
	}
	if envelope.Data.Version != "test-version" {
		t.Fatalf("version = %q, want test-version", envelope.Data.Version)
	}
	if envelope.Data.Commit != "test-commit" || envelope.Data.BuiltAt == "" || envelope.Data.GoVersion == "" {
		t.Fatalf("build info incomplete: %+v", envelope.Data)
	}
}

func TestRequestIDIsEchoedAsTraceID(t *testing.T) {
	handler, _ := newTestRouter(t, &fakeModel{reply: "ok"})

	rec := postChat(t, handler, `{"content":"hello"}`, map[string]string{"X-Request-ID": "req-123"})
	envelope := decodeEnvelope(t, rec)
	if rec.Header().Get("X-Request-ID") != "req-123" {
		t.Fatalf("response request id = %q, want req-123", rec.Header().Get("X-Request-ID"))
	}
	if envelope.TraceID != "req-123" {
		t.Fatalf("trace_id = %q, want req-123", envelope.TraceID)
	}
}

type sseEvent struct {
	Type         string     `json:"type"`
	Status       string     `json:"status"`
	Stage        string     `json:"stage"`
	SessionID    string     `json:"session_id"`
	Title        string     `json:"title"`
	Content      string     `json:"content"`
	MessageID    string     `json:"message_id"`
	CallID       string     `json:"call_id"`
	Name         string     `json:"name"`
	Arguments    string     `json:"arguments"`
	Result       string     `json:"result"`
	Error        string     `json:"error"`
	DurationMS   *int64     `json:"duration_ms"`
	Truncated    bool       `json:"truncated"`
	Code         int        `json:"code"`
	Message      string     `json:"message"`
	AgentName    string     `json:"agent_name"`
	ApprovalID   string     `json:"approval_id"`
	CheckpointID string     `json:"checkpoint_id"`
	InterruptID  string     `json:"interrupt_id"`
	ToolName     string     `json:"tool_name"`
	Reason       string     `json:"reason"`
	Usage        *dto.Usage `json:"usage"`
	Cost         *dto.Cost  `json:"cost"`
}

func parseSSE(t *testing.T, body string) []sseEvent {
	t.Helper()
	var events []sseEvent
	var eventType string
	var dataLines []string
	flush := func() {
		if len(dataLines) == 0 {
			return
		}
		var event sseEvent
		if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &event); err != nil {
			t.Fatalf("decode SSE data %q: %v", strings.Join(dataLines, "\n"), err)
		}
		if eventType == "" {
			t.Fatalf("SSE event missing event: line: %s", strings.Join(dataLines, "\n"))
		}
		if event.Type != eventType {
			t.Fatalf("event line %q does not match data type %q", eventType, event.Type)
		}
		if event.Type == "" {
			t.Fatalf("SSE event missing type: %s", strings.Join(dataLines, "\n"))
		}
		events = append(events, event)
		eventType = ""
		dataLines = nil
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		case line == "":
			flush()
		}
	}
	flush()
	return events
}

func readSSEEvent(reader *bufio.Reader) (sseEvent, error) {
	var eventType string
	var dataLines []string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return sseEvent{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		case line == "":
			if len(dataLines) == 0 {
				continue
			}
			var event sseEvent
			if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &event); err != nil {
				return sseEvent{}, fmt.Errorf("decode SSE data %q: %w", strings.Join(dataLines, "\n"), err)
			}
			if eventType == "" {
				return sseEvent{}, fmt.Errorf("SSE event missing event: line: %s", strings.Join(dataLines, "\n"))
			}
			if event.Type != eventType {
				return sseEvent{}, fmt.Errorf("event line %q does not match data type %q", eventType, event.Type)
			}
			return event, nil
		}
	}
}

func postStream(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestChatStreamSuccessEmitsOrderedEventsAndReplay(t *testing.T) {
	fake := &fakeModel{reply: "streamed reply"}
	handler, st := newTestRouter(t, fake)

	rec := postStream(t, handler, `{"content":"hello"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	if contentType := rec.Header().Get("Content-Type"); !strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("content type = %q, want text/event-stream", contentType)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache control = %q, want no-cache", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("x-accel-buffering = %q, want no", rec.Header().Get("X-Accel-Buffering"))
	}
	if rec.Header().Get("Connection") != "keep-alive" {
		t.Fatalf("connection = %q, want keep-alive", rec.Header().Get("Connection"))
	}

	events := parseSSE(t, rec.Body.String())
	if len(events) < 4 {
		t.Fatalf("event count = %d, want at least ready, session, delta, done: %+v", len(events), events)
	}
	if events[0].Type != "ready" || events[0].Status != "connected" {
		t.Fatalf("first event = %+v, want ready/connected", events[0])
	}
	if events[1].Type != "session" || events[1].SessionID == "" || events[1].Title == "" {
		t.Fatalf("second event = %+v, want populated session", events[1])
	}

	var deltas []string
	var progress []sseEvent
	var done sseEvent
	for index, event := range events[2:] {
		switch event.Type {
		case "delta":
			deltas = append(deltas, event.Content)
		case "progress":
			if event.Stage == "" || event.Message == "" {
				t.Fatalf("progress event missing stage or message: %+v", event)
			}
			progress = append(progress, event)
		case "done":
			done = event
			if index != len(events[2:])-1 {
				t.Fatalf("done must be the final event, got %+v after it", events[2:][index+1:])
			}
		default:
			t.Fatalf("unexpected event type %q in %+v", event.Type, event)
		}
	}
	if len(progress) != 2 || progress[0].Stage != "prepare" || progress[1].Stage != "run" {
		t.Fatalf("progress events = %+v, want prepare then run", progress)
	}
	if len(deltas) < 2 {
		t.Fatalf("delta count = %d, want at least 2", len(deltas))
	}
	if got := strings.Join(deltas, ""); got != "streamed reply" {
		t.Fatalf("delta text = %q, want streamed reply", got)
	}
	if done.Type != "done" || done.SessionID != events[1].SessionID || done.MessageID == "" {
		t.Fatalf("done event = %+v, want session %q and message id", done, events[1].SessionID)
	}

	messages, err := st.ListMessages(context.Background(), events[1].SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("message count = %d, want 2", len(messages))
	}
	if messages[0].Role != store.RoleUser || messages[0].Content != "hello" {
		t.Fatalf("first message = %+v, want user hello", messages[0])
	}
	assistant := messages[1]
	if assistant.Role != store.RoleAssistant || assistant.Content != "streamed reply" {
		t.Fatalf("assistant message = %+v, want full streamed reply", assistant)
	}
	if assistant.ID != done.MessageID {
		t.Fatalf("done message id = %q, want %q", done.MessageID, assistant.ID)
	}

	var replay []struct {
		Type      string `json:"type"`
		Status    string `json:"status"`
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal([]byte(assistant.RenderEvents), &replay); err != nil {
		t.Fatalf("decode render_events %q: %v", assistant.RenderEvents, err)
	}
	replayTypes := make(map[string]bool, len(replay))
	for _, event := range replay {
		replayTypes[event.Type] = true
	}
	if !replayTypes["session"] || !replayTypes["done"] {
		t.Fatalf("render_events missing session/done: %+v", replay)
	}
	if replayTypes["delta"] || replayTypes["heartbeat"] {
		t.Fatalf("render_events must exclude delta and heartbeat: %+v", replay)
	}

	var sawSystem, sawUser bool
	for _, message := range fake.got {
		if message.Role == schema.System && strings.Contains(message.Content, "test assistant") {
			sawSystem = true
		}
		if message.Role == schema.User && message.Content == "hello" {
			sawUser = true
		}
	}
	if !sawSystem || !sawUser {
		t.Fatalf("model input missing system prompt or user message: %+v", fake.got)
	}
}

func TestChatStreamModelErrorKeepsUserMessageAndOmitsAssistant(t *testing.T) {
	fake := &fakeModel{streamErr: errors.New("stream upstream unavailable")}
	handler, st := newTestRouter(t, fake)

	rec := postStream(t, handler, `{"content":"hello"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "stream upstream unavailable") {
		t.Fatal("stream response leaked the upstream error")
	}
	events := parseSSE(t, rec.Body.String())
	if len(events) < 3 {
		t.Fatalf("event count = %d, want ready, session, error: %+v", len(events), events)
	}
	if events[0].Type != "ready" || events[1].Type != "session" {
		t.Fatalf("unexpected leading events: %+v", events)
	}
	last := events[len(events)-1]
	if last.Type != "error" || last.Code != 500 || last.Message != "internal server error" {
		t.Fatalf("last event = %+v, want error 500 internal server error", last)
	}
	for _, event := range events {
		if event.Type == "done" {
			t.Fatalf("error stream must not send done: %+v", events)
		}
	}

	messages, err := st.ListMessages(context.Background(), events[1].SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser || messages[0].Content != "hello" {
		t.Fatalf("messages = %+v, want exactly one user message", messages)
	}
}

func TestChatStreamRejectsEmptyContent(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: "unused"})

	events := parseSSE(t, postStream(t, handler, `{"content":"   "}`).Body.String())
	if len(events) != 2 || events[0].Type != "ready" || events[1].Type != "error" {
		t.Fatalf("events = %+v, want ready then error", events)
	}
	if events[1].Code != 400 || !strings.Contains(events[1].Message, "content") {
		t.Fatalf("error event = %+v, want 400 content error", events[1])
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatStreamRejectsInvalidJSON(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: "unused"})

	events := parseSSE(t, postStream(t, handler, `not json`).Body.String())
	if len(events) != 1 || events[0].Type != "error" || events[0].Code != 400 {
		t.Fatalf("events = %+v, want a single 400 error event", events)
	}
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("session count = %d, want 0", len(sessions))
	}
}

func TestChatStreamHeartbeatAndDisconnectCancelsRun(t *testing.T) {
	gate := make(chan struct{})
	ctxObserved := make(chan struct{})
	fake := &fakeModel{reply: "first chunk", streamGate: gate, ctxObserved: ctxObserved}
	handler, st := newTestRouterWithHeartbeat(t, fake, 20*time.Millisecond)

	server := httptest.NewServer(handler)
	defer func() {
		close(gate)
		server.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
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
	if response.StatusCode != http.StatusOK {
		t.Fatalf("http status = %d, want 200", response.StatusCode)
	}

	reader := bufio.NewReader(response.Body)
	type readResult struct {
		event sseEvent
		err   error
	}
	reads := make(chan readResult)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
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

	var sessionID string
	sawDelta := false
	sawDone := false
	heartbeats := 0
	deadline := time.After(5 * time.Second)
	for heartbeats < 2 {
		var event sseEvent
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for heartbeats; saw delta=%v session=%q", sawDelta, sessionID)
		case result := <-reads:
			if result.err != nil {
				t.Fatalf("read SSE event: %v", result.err)
			}
			event = result.event
		}
		switch event.Type {
		case "session":
			sessionID = event.SessionID
		case "delta":
			sawDelta = true
		case "done":
			sawDone = true
		case "ready":
			if event.Status != "heartbeat" || !sawDelta || sessionID == "" {
				continue
			}
			if event.SessionID != sessionID {
				t.Fatalf("heartbeat session = %q, want %q", event.SessionID, sessionID)
			}
			heartbeats++
		}
	}
	if sawDone {
		t.Fatal("received done before the client disconnected")
	}

	cancel()
	_ = response.Body.Close()

	select {
	case <-ctxObserved:
	case <-time.After(5 * time.Second):
		t.Fatal("run context was not canceled after client disconnect")
	}

	// Give the handler a moment to observe the canceled context and return.
	time.Sleep(50 * time.Millisecond)
	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("session count = %d, want 1: %+v", len(sessions), sessions)
	}
	messages, err := st.ListMessages(context.Background(), sessions[0].ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want exactly one user message", messages)
	}
}
