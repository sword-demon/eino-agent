package httpx_test

import (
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
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/gin-gonic/gin"

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
)

type fakeModel struct {
	reply string
	err   error
	got   []*schema.Message
}

func (f *fakeModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	f.got = append([]*schema.Message(nil), input...)
	if f.err != nil {
		return nil, f.err
	}
	return schema.AssistantMessage(f.reply, nil), nil
}

func (f *fakeModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("stream not implemented in fake")
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestRouter(t *testing.T, chatModel model.BaseModel[*schema.Message]) (http.Handler, *store.Store) {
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

	assistant, err := agent.New(context.Background(), chatModel, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	return httpx.NewRouter(httpx.Deps{
		Chat:   service,
		Logger: testLogger(),
		Build: dto.BuildInfo{
			Version: "test-version",
			Commit:  "test-commit",
			BuiltAt: "2026-12-07T00:00:00Z",
		},
		MaxBodyBytes: 1 << 20,
	}), st
}

type chatEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
		Content   string `json:"content"`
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

func TestChatReusesSessionAndSendsOnlyCurrentTurn(t *testing.T) {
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

	for _, message := range fake.got {
		if message.Role == schema.User && message.Content == "one" {
			t.Fatal("ticket 01 must send only the current turn to the model")
		}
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

	foreign, err := st.CreateSession(context.Background(), "other-user")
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
	handler := httpx.NewRouter(httpx.Deps{Logger: testLogger(), Build: dto.BuildInfo{Version: "test-version"}})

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
