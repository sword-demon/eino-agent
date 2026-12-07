package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/conversation"
	"eino-agent/internal/store"
)

type historyModel struct {
	mu     sync.Mutex
	inputs [][]*schema.Message
	round  int
}

func (m *historyModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	m.inputs = append(m.inputs, cloneMessages(input))
	m.round++
	round := m.round
	m.mu.Unlock()
	return schema.AssistantMessage(fmt.Sprintf("answer-%d", round), nil), nil
}

func (m *historyModel) Stream(ctx context.Context, input []*schema.Message, _ ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	m.mu.Lock()
	m.inputs = append(m.inputs, cloneMessages(input))
	m.round++
	round := m.round
	m.mu.Unlock()

	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		writer.Send(schema.AssistantMessage(fmt.Sprintf("answer-%d", round), nil), nil)
	}()
	return reader, nil
}

func (m *historyModel) snapshot() [][]*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]*schema.Message, len(m.inputs))
	for i, input := range m.inputs {
		out[i] = cloneMessages(input)
	}
	return out
}

func cloneMessages(input []*schema.Message) []*schema.Message {
	out := make([]*schema.Message, len(input))
	for i, message := range input {
		if message == nil {
			continue
		}
		copied := *message
		out[i] = &copied
	}
	return out
}

type apiResponse struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	TraceID string          `json:"trace_id"`
}

type sessionItem struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	ProjectPath string    `json:"project_path"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type sessionPage struct {
	Items      []sessionItem `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextOffset int           `json:"next_offset"`
}

type messageItem struct {
	ID           string          `json:"id"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	RenderEvents json.RawMessage `json:"render_events"`
	CreatedAt    time.Time       `json:"created_at"`
}

type messagePage struct {
	Items      []messageItem `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextOffset int           `json:"next_offset"`
}

func requestAPI(t *testing.T, handler http.Handler, method, path string) apiResponse {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s http status = %d, want 200: %s", method, path, rec.Code, rec.Body.String())
	}
	var response apiResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode %s %s response %q: %v", method, path, rec.Body.String(), err)
	}
	return response
}

func decodeData[T any](t *testing.T, response apiResponse) T {
	t.Helper()
	if response.Code != 0 {
		t.Fatalf("response code = %d, message = %q", response.Code, response.Message)
	}
	var data T
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("decode response data %q: %v", string(response.Data), err)
	}
	return data
}

func TestSessionsListDetailMessagesAndSoftDelete(t *testing.T) {
	fake := &fakeModel{reply: "assistant answer"}
	handler, st := newTestRouter(t, fake)

	first := decodeEnvelope(t, postChat(t, handler, `{"content":"First session question"}`, nil))
	if first.Code != 0 || first.Data.SessionID == "" {
		t.Fatalf("first chat = %+v", first)
	}
	stream := parseSSE(t, postStream(t, handler, `{"content":"Second session question"}`).Body.String())
	if len(stream) < 2 || stream[1].Type != "session" {
		t.Fatalf("second stream events = %+v", stream)
	}
	secondID := stream[1].SessionID

	page := decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions?limit=1&offset=0"))
	if len(page.Items) != 1 || page.Items[0].ID != secondID {
		t.Fatalf("first session page = %+v, want newest session %q", page, secondID)
	}
	if !page.HasMore || page.NextOffset != 1 {
		t.Fatalf("first page pagination = has_more %v, next_offset %d", page.HasMore, page.NextOffset)
	}
	if page.Items[0].Title != "Second session question" {
		t.Fatalf("session title = %q, want first user message", page.Items[0].Title)
	}

	page = decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions?limit=1&offset=1"))
	if len(page.Items) != 1 || page.Items[0].ID != first.Data.SessionID {
		t.Fatalf("second session page = %+v, want first session", page)
	}
	if page.HasMore || page.NextOffset != 2 {
		t.Fatalf("second page pagination = has_more %v, next_offset %d", page.HasMore, page.NextOffset)
	}

	detail := decodeData[sessionItem](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+secondID))
	if detail.ID != secondID || detail.Title != "Second session question" || detail.CreatedAt.IsZero() {
		t.Fatalf("session detail = %+v", detail)
	}

	messages := decodeData[messagePage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+secondID+"/messages?limit=1&offset=0"))
	if len(messages.Items) != 1 || messages.Items[0].Role != "user" || messages.Items[0].Content != "Second session question" {
		t.Fatalf("first message page = %+v", messages)
	}
	if !messages.HasMore || messages.NextOffset != 1 {
		t.Fatalf("message pagination = has_more %v, next_offset %d", messages.HasMore, messages.NextOffset)
	}

	messages = decodeData[messagePage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+secondID+"/messages?limit=1&offset=1"))
	if len(messages.Items) != 1 || messages.Items[0].Role != "assistant" || messages.Items[0].Content != "assistant answer" {
		t.Fatalf("second message page = %+v", messages)
	}
	if messages.HasMore || messages.NextOffset != 2 {
		t.Fatalf("second message pagination = has_more %v, next_offset %d", messages.HasMore, messages.NextOffset)
	}
	var replay []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(messages.Items[0].RenderEvents, &replay); err != nil {
		t.Fatalf("decode render_events %q: %v", messages.Items[0].RenderEvents, err)
	}
	if len(replay) == 0 {
		t.Fatalf("assistant render_events is empty")
	}

	deleted := requestAPI(t, handler, http.MethodDelete, "/api/sessions/"+secondID)
	if deleted.Code != 0 {
		t.Fatalf("delete response = %+v", deleted)
	}
	if got := requestAPI(t, handler, http.MethodGet, "/api/sessions/"+secondID); got.Code == 0 {
		t.Fatalf("deleted session detail still visible: %+v", got)
	}
	page = decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions?limit=20&offset=0"))
	for _, item := range page.Items {
		if item.ID == secondID {
			t.Fatalf("deleted session remains in list: %+v", page)
		}
	}
	persisted, err := st.ListMessages(context.Background(), secondID)
	if err != nil {
		t.Fatalf("list messages after soft delete: %v", err)
	}
	if len(persisted) != 2 {
		t.Fatalf("soft delete removed messages: %+v", persisted)
	}
}

func TestChatStreamSessionEventUsesGeneratedTitle(t *testing.T) {
	handler, _ := newTestRouter(t, &fakeModel{reply: "reply"})

	events := parseSSE(t, postStream(t, handler, `{"content":"  Explain   goroutines\nplease "}`).Body.String())
	if len(events) < 2 || events[1].Type != "session" {
		t.Fatalf("events = %+v", events)
	}
	if events[1].Title != "Explain goroutines please" {
		t.Fatalf("session title = %q, want normalized first message", events[1].Title)
	}
}

func TestChatUsesHistoryAndPersistedProfile(t *testing.T) {
	recorder := &historyModel{}
	handler, st := newTestRouter(t, recorder)

	first := decodeEnvelope(t, postChat(t, handler, `{
		"content":"first question",
		"profile":{
			"user_type":"student",
			"skill_level":"beginner",
			"goal_type":"learn",
			"purchased_courses":["Go basics"],
			"current_topic":"goroutines",
			"current_stage":"basics"
		}
	}`, nil))
	if first.Code != 0 || first.Data.SessionID == "" {
		t.Fatalf("first chat = %+v", first)
	}

	second := decodeEnvelope(t, postChat(t, handler, fmt.Sprintf(`{"session_id":%q,"content":"second question"}`, first.Data.SessionID), nil))
	if second.Code != 0 || second.Data.Content != "answer-2" {
		t.Fatalf("second chat = %+v", second)
	}

	inputs := recorder.snapshot()
	if len(inputs) != 2 {
		t.Fatalf("model calls = %d, want 2", len(inputs))
	}
	secondInput := inputs[1]
	var systemText, userText, assistantText string
	for _, message := range secondInput {
		switch message.Role {
		case schema.System:
			if strings.Contains(message.Content, "student") {
				systemText = message.Content
			}
		case schema.User:
			userText += message.Content + "\n"
		case schema.Assistant:
			assistantText += message.Content + "\n"
		}
	}
	for _, fragment := range []string{"student", "beginner", "goroutines", "Go basics", "basics"} {
		if !strings.Contains(systemText, fragment) {
			t.Fatalf("system prompt missing %q: %q", fragment, systemText)
		}
	}
	if !strings.Contains(userText, "first question") || !strings.Contains(assistantText, "answer-1") {
		t.Fatalf("history missing first turn: user=%q assistant=%q", userText, assistantText)
	}
	if strings.Count(userText, "second question") != 1 {
		t.Fatalf("current user message duplicated in input: %q", userText)
	}

	profile, err := st.GetProfile(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	if profile.UserType != "student" || profile.SkillLevel != "beginner" || profile.CurrentTopic != "goroutines" {
		t.Fatalf("profile = %+v", profile)
	}
	if len(profile.PurchasedCourses) != 1 || profile.PurchasedCourses[0] != "Go basics" {
		t.Fatalf("purchased courses = %+v", profile.PurchasedCourses)
	}
}

func TestChatTrimsHistoryToTwentyMessages(t *testing.T) {
	recorder := &historyModel{}
	handler, _ := newTestRouter(t, recorder)

	var sessionID string
	for i := 1; i <= 12; i++ {
		body := fmt.Sprintf(`{"content":"q%d"}`, i)
		if sessionID != "" {
			body = fmt.Sprintf(`{"session_id":%q,"content":"q%d"}`, sessionID, i)
		}
		response := decodeEnvelope(t, postChat(t, handler, body, nil))
		if response.Code != 0 {
			t.Fatalf("round %d = %+v", i, response)
		}
		sessionID = response.Data.SessionID
	}

	inputs := recorder.snapshot()
	last := inputs[len(inputs)-1]
	var contents []string
	for _, message := range last {
		if message.Role == schema.User || message.Role == schema.Assistant {
			contents = append(contents, message.Content)
		}
	}
	if len(contents) != 21 {
		t.Fatalf("history + current = %d, want 20 + 1: %v", len(contents), contents)
	}
	for _, content := range contents {
		if content == "q1" || content == "answer-1" {
			t.Fatalf("history was not trimmed: %v", contents)
		}
	}
}

func TestSessionPaginationDefaultsAndCaps(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: "unused"})
	for i := 0; i < 21; i++ {
		if _, err := st.CreateSession(context.Background(), conversation.DemoUserID, ""); err != nil {
			t.Fatalf("create session %d: %v", i, err)
		}
	}

	page := decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions"))
	if len(page.Items) != 20 || !page.HasMore || page.NextOffset != 20 {
		t.Fatalf("default session page = %+v, want 20 items and has_more", page)
	}
	page = decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions?limit=100"))
	if len(page.Items) != 21 || page.HasMore || page.NextOffset != 21 {
		t.Fatalf("max session page = %+v, want all 21 items", page)
	}

	session, err := st.CreateSession(context.Background(), conversation.DemoUserID, "")
	if err != nil {
		t.Fatalf("create message session: %v", err)
	}
	for i := 0; i < 51; i++ {
		if _, err := st.AppendMessage(context.Background(), session.ID, store.RoleUser, fmt.Sprintf("m%d", i)); err != nil {
			t.Fatalf("append message %d: %v", i, err)
		}
	}
	messages := decodeData[messagePage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+session.ID+"/messages"))
	if len(messages.Items) != 50 || !messages.HasMore || messages.NextOffset != 50 {
		t.Fatalf("default message page = %+v, want 50 items and has_more", messages)
	}
	messages = decodeData[messagePage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+session.ID+"/messages?limit=200"))
	if len(messages.Items) != 51 || messages.HasMore || messages.NextOffset != 51 {
		t.Fatalf("max message page = %+v, want all 51 items", messages)
	}
}

func TestSessionRoutesRejectForeignSessionsAndBadPagination(t *testing.T) {
	handler, st := newTestRouter(t, &fakeModel{reply: "unused"})
	foreign, err := st.CreateSession(context.Background(), "other-user", "")
	if err != nil {
		t.Fatalf("create foreign session: %v", err)
	}
	page := decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions"))
	if len(page.Items) != 0 {
		t.Fatalf("foreign session leaked into list: %+v", page)
	}

	for _, path := range []string{
		"/api/sessions/" + foreign.ID,
		"/api/sessions/" + foreign.ID + "/messages",
	} {
		if got := requestAPI(t, handler, http.MethodGet, path); got.Code != 403 {
			t.Fatalf("GET %s code = %d, want 403: %+v", path, got.Code, got)
		}
	}
	if got := requestAPI(t, handler, http.MethodDelete, "/api/sessions/"+foreign.ID); got.Code != 403 {
		t.Fatalf("DELETE foreign code = %d, want 403: %+v", got.Code, got)
	}
	if got := requestAPI(t, handler, http.MethodGet, "/api/sessions/missing"); got.Code != 400 {
		t.Fatalf("missing session code = %d, want 400: %+v", got.Code, got)
	}

	for _, path := range []string{
		"/api/sessions?limit=0",
		"/api/sessions?limit=101",
		"/api/sessions?limit=bad",
		"/api/sessions/" + foreign.ID + "/messages?limit=201",
		"/api/sessions/" + foreign.ID + "/messages?limit=0",
	} {
		if got := requestAPI(t, handler, http.MethodGet, path); got.Code != 400 {
			t.Fatalf("GET %s code = %d, want 400: %+v", path, got.Code, got)
		}
	}
}
