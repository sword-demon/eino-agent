package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

// newWorkspaceRouter wires the router with a real workspace root so
// project_path overrides can be validated.
func newWorkspaceRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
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
	h, _ := httpx.NewRouter(httpx.Deps{
		Chat:          service,
		Sessions:      service,
		WorkspaceRoot: root,
		Logger:        testLogger(),
		Build: dto.BuildInfo{
			Version: "test-version",
			Commit:  "test-commit",
			BuiltAt: "2026-12-07T00:00:00Z",
		},
		MaxBodyBytes: 1 << 20,
	})
	return h, st
}

type projectChatEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		SessionID    string           `json:"session_id"`
		MessageID    string           `json:"message_id"`
		Content      string           `json:"content"`
		RenderEvents []map[string]any `json:"render_events"`
		Interrupted  bool             `json:"interrupted"`
	} `json:"data"`
}

func decodeProjectChat(t *testing.T, body string) projectChatEnvelope {
	t.Helper()
	var envelope projectChatEnvelope
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("decode chat response %q: %v", body, err)
	}
	return envelope
}

func TestChatAcceptsProjectPathInsideWorkspace(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	handler, st := newWorkspaceRouter(t, &fakeModel{reply: "reply"}, root)

	rec := postChat(t, handler, `{"content":"hello","project_path":"sub"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	envelope := decodeProjectChat(t, rec.Body.String())
	if envelope.Code != 0 {
		t.Fatalf("code = %d, message = %q", envelope.Code, envelope.Message)
	}
	if envelope.Data.SessionID == "" || envelope.Data.MessageID == "" || envelope.Data.Content != "reply" {
		t.Fatalf("data = %+v", envelope.Data)
	}
	if envelope.Data.Interrupted {
		t.Fatalf("interrupted = true, want false: %+v", envelope.Data)
	}

	// The non-streaming turn now returns the replayable timeline it persisted.
	if len(envelope.Data.RenderEvents) == 0 {
		t.Fatalf("render_events empty: %+v", envelope.Data)
	}
	types := make([]string, 0, len(envelope.Data.RenderEvents))
	for _, event := range envelope.Data.RenderEvents {
		kind, _ := event["type"].(string)
		types = append(types, kind)
	}
	if types[0] != "ready" || types[len(types)-1] != "done" {
		t.Fatalf("render event types = %v, want ready first and done last", types)
	}
	var sawProgress bool
	for _, event := range envelope.Data.RenderEvents {
		if event["type"] == "progress" {
			sawProgress = true
			if event["stage"] == "" || event["message"] == "" {
				t.Fatalf("progress event = %+v", event)
			}
		}
	}
	if !sawProgress {
		t.Fatalf("render_events missing progress: %v", types)
	}

	session, err := st.GetSession(context.Background(), envelope.Data.SessionID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if want := filepath.Join(root, "sub"); session.ProjectPath != want {
		t.Fatalf("session project path = %q, want %q", session.ProjectPath, want)
	}

	messages, err := st.ListMessages(context.Background(), envelope.Data.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 || len(messages[1].RenderEvents) == 0 || messages[1].RenderEvents == "[]" {
		t.Fatalf("assistant message render events = %+v", messages)
	}
}

func TestChatDefaultsProjectPathToWorkspaceRoot(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	handler, st := newWorkspaceRouter(t, &fakeModel{reply: "reply"}, root)

	envelope := decodeProjectChat(t, postChat(t, handler, `{"content":"hello"}`, nil).Body.String())
	if envelope.Code != 0 {
		t.Fatalf("code = %d, message = %q", envelope.Code, envelope.Message)
	}
	session, err := st.GetSession(context.Background(), envelope.Data.SessionID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.ProjectPath != root {
		t.Fatalf("session project path = %q, want %q", session.ProjectPath, root)
	}
}

func TestChatRejectsInvalidProjectPath(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	outside := canonicalPath(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	handler, st := newWorkspaceRouter(t, &fakeModel{reply: "unused"}, root)

	cases := []struct {
		name        string
		projectPath string
		wantCode    int
	}{
		{"parent traversal", "../outside", 403},
		{"absolute outside", outside, 403},
		{"missing directory", "does-not-exist", 400},
		{"not a directory", "file.txt", 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"content":"hello","project_path":%q}`, tc.projectPath)
			rec := postChat(t, handler, body, nil)
			envelope := decodeProjectChat(t, rec.Body.String())
			if envelope.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d (body %s)", envelope.Code, tc.wantCode, rec.Body.String())
			}
			if envelope.Data.SessionID != "" {
				t.Fatalf("rejected turn created session %q", envelope.Data.SessionID)
			}
		})
	}

	sessions, err := st.ListSessions(context.Background(), conversation.DemoUserID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("sessions = %+v, want none", sessions)
	}
}

func TestChatStreamRejectsInvalidProjectPath(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	handler, _ := newWorkspaceRouter(t, &fakeModel{reply: "unused"}, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"hello","project_path":"../escape"}`).Body.String())
	if len(events) != 1 || events[0].Type != "error" || events[0].Code != 403 {
		t.Fatalf("events = %+v, want a single error 403", events)
	}
}

func TestSessionsExposeProjectPath(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	handler, _ := newWorkspaceRouter(t, &fakeModel{reply: "reply"}, root)

	envelope := decodeProjectChat(t, postChat(t, handler, `{"content":"hello","project_path":"proj"}`, nil).Body.String())
	if envelope.Code != 0 {
		t.Fatalf("code = %d, message = %q", envelope.Code, envelope.Message)
	}

	detail := decodeData[sessionItem](t, requestAPI(t, handler, http.MethodGet, "/api/sessions/"+envelope.Data.SessionID))
	if want := filepath.Join(root, "proj"); detail.ProjectPath != want {
		t.Fatalf("detail project path = %q, want %q", detail.ProjectPath, want)
	}

	page := decodeData[sessionPage](t, requestAPI(t, handler, http.MethodGet, "/api/sessions"))
	if len(page.Items) != 1 || page.Items[0].ProjectPath != filepath.Join(root, "proj") {
		t.Fatalf("list project paths = %+v", page.Items)
	}
}
