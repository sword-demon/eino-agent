package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
	workspacetool "eino-agent/internal/tool"
)

func newApprovalRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	workspaceTools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	terminalTool, err := workspacetool.NewTerminalTool(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build terminal tool: %v", err)
	}
	tools := append(workspaceTools, terminalTool)
	assistant, err := agent.NewWithSubAgentsAndOptions(context.Background(), chatModel, "You are a test assistant.", 4, tools, agent.Options{
		CheckPointStore: st.Checkpoints(),
		ApprovalStore:   st,
	})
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
		Logger:        testLogger(),
		WorkspaceRoot: root,
	})
	return h, st
}

func postResume(t *testing.T, handler http.Handler, sessionID, approvalID, decision, comment string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"session_id":  sessionID,
		"approval_id": approvalID,
		"decision":    decision,
		"comment":     comment,
	})
	if err != nil {
		t.Fatalf("marshal resume: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/chat/resume", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func interruptEvent(t *testing.T, events []sseEvent) sseEvent {
	t.Helper()
	for _, event := range events {
		if event.Type == "interrupt" {
			return event
		}
	}
	t.Fatalf("interrupt event missing: %+v", events)
	return sseEvent{}
}

func sessionIDFromEvents(t *testing.T, events []sseEvent) string {
	t.Helper()
	for _, event := range events {
		if event.Type == "session" && event.SessionID != "" {
			return event.SessionID
		}
	}
	t.Fatalf("session event missing: %+v", events)
	return ""
}

func doneEvent(t *testing.T, events []sseEvent) sseEvent {
	t.Helper()
	for _, event := range events {
		if event.Type == "done" {
			return event
		}
	}
	t.Fatalf("done event missing: %+v", events)
	return sseEvent{}
}

func errorEvent(t *testing.T, events []sseEvent) sseEvent {
	t.Helper()
	for _, event := range events {
		if event.Type == "error" {
			return event
		}
	}
	t.Fatalf("error event missing: %+v", events)
	return sseEvent{}
}

func TestApprovalApproveExecutesCommandAndCleansUp(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "marker.txt")
	if err := os.WriteFile(marker, []byte("delete me"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除 marker.txt。", nil),
	}}
	handler, st := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除 marker"}`).Body.String())
	interrupt := interruptEvent(t, events)
	sessionID := sessionIDFromEvents(t, events)
	if interrupt.SessionID != sessionID {
		t.Fatalf("interrupt session = %q, want %q", interrupt.SessionID, sessionID)
	}
	if interrupt.ApprovalID == "" || interrupt.CheckpointID == "" || interrupt.InterruptID == "" {
		t.Fatalf("interrupt missing approval identifiers: %+v", interrupt)
	}
	if interrupt.ToolName != "terminal_exec" || !strings.Contains(interrupt.Reason, "rm") {
		t.Fatalf("interrupt tool/reason = %+v", interrupt)
	}

	approval, err := st.GetApproval(context.Background(), interrupt.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != store.ApprovalPending || approval.SessionID != sessionID {
		t.Fatalf("approval = %+v", approval)
	}
	if !strings.Contains(approval.Arguments, "rm -rf marker.txt") {
		t.Fatalf("approval arguments = %q", approval.Arguments)
	}
	if _, ok, err := st.LoadCheckpoint(context.Background(), approval.CheckpointID); err != nil || !ok {
		t.Fatalf("checkpoint before resume: ok=%v err=%v", ok, err)
	}

	resumed := parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "approve", "").Body.String())
	done := doneEvent(t, resumed)
	if done.MessageID == "" {
		t.Fatalf("done event = %+v", done)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker still exists after approved command: %v", err)
	}
	approval, err = st.GetApproval(context.Background(), interrupt.ApprovalID)
	if err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if approval.Status != store.ApprovalExecuted {
		t.Fatalf("approval status = %q, want executed", approval.Status)
	}
	if _, ok, err := st.LoadCheckpoint(context.Background(), approval.CheckpointID); err != nil || ok {
		t.Fatalf("checkpoint after resume: ok=%v err=%v", ok, err)
	}
}

func TestApprovalRejectKeepsFileAndRecordsComment(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf keep.txt"}`),
		schema.AssistantMessage("已按你的要求取消。", nil),
	}}
	handler, st := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除 keep"}`).Body.String())
	interrupt := interruptEvent(t, events)
	sessionID := sessionIDFromEvents(t, events)

	resumed := parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "reject", "不要删除").Body.String())
	doneEvent(t, resumed)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker should remain after reject: %v", err)
	}
	approval, err := st.GetApproval(context.Background(), interrupt.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != store.ApprovalRejected || approval.Comment != "不要删除" {
		t.Fatalf("approval = %+v", approval)
	}
	if _, ok, err := st.LoadCheckpoint(context.Background(), approval.CheckpointID); err != nil || ok {
		t.Fatalf("checkpoint after reject: ok=%v err=%v", ok, err)
	}
	foundRejection := false
	for _, event := range resumed {
		if event.Type == "tool_result" && strings.Contains(event.Result, "用户拒绝执行") && strings.Contains(event.Result, "不要删除") {
			foundRejection = true
		}
	}
	if !foundRejection {
		t.Fatalf("rejection tool result missing: %+v", resumed)
	}
}

func TestApprovalDuplicateResumeIsRejected(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除。", nil),
	}}
	handler, _ := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除"}`).Body.String())
	interrupt := interruptEvent(t, events)
	sessionID := sessionIDFromEvents(t, events)
	doneEvent(t, parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "approve", "").Body.String()))

	duplicate := parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "approve", "").Body.String())
	failure := errorEvent(t, duplicate)
	if failure.Code != 400 || !strings.Contains(failure.Message, "no longer pending") {
		t.Fatalf("duplicate error = %+v", failure)
	}
}

func TestApprovalMissingCheckpointIsRejected(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除。", nil),
	}}
	handler, st := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除"}`).Body.String())
	interrupt := interruptEvent(t, events)
	sessionID := sessionIDFromEvents(t, events)
	if err := st.DeleteCheckpoint(context.Background(), interrupt.CheckpointID); err != nil {
		t.Fatalf("delete checkpoint: %v", err)
	}

	failure := errorEvent(t, parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "approve", "").Body.String()))
	if failure.Code != 400 || !strings.Contains(failure.Message, "checkpoint") {
		t.Fatalf("missing checkpoint error = %+v", failure)
	}
}

func TestApprovalFromAnotherSessionIsForbidden(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除。", nil),
	}}
	handler, st := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除"}`).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	other, err := st.CreateSession(context.Background(), conversation.DemoUserID, "")
	if err != nil {
		t.Fatalf("create other session: %v", err)
	}
	foreign := &store.Approval{SessionID: other.ID, CheckpointID: "missing", ToolName: "terminal_exec"}
	if err := st.CreateApproval(context.Background(), foreign); err != nil {
		t.Fatalf("create foreign approval: %v", err)
	}

	failure := errorEvent(t, parseSSE(t, postResume(t, handler, sessionID, foreign.ID, "approve", "").Body.String()))
	if failure.Code != 403 || !strings.Contains(failure.Message, "does not belong") {
		t.Fatalf("foreign approval error = %+v", failure)
	}
}

func TestApprovalSecondPendingCommandIsRejected(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm-1", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		toolCallMessage("call-rm-2", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("先处理已有审批。", nil),
	}}
	handler, st := newApprovalRouter(t, fake, root)

	first := parseSSE(t, postStream(t, handler, `{"content":"删除"}`).Body.String())
	firstInterrupt := interruptEvent(t, first)
	sessionID := sessionIDFromEvents(t, first)

	body, err := json.Marshal(map[string]string{"session_id": sessionID, "content": "再删除一次"})
	if err != nil {
		t.Fatal(err)
	}
	second := parseSSE(t, postStream(t, handler, string(body)).Body.String())
	for _, event := range second {
		if event.Type == "interrupt" {
			t.Fatalf("second command created another interrupt: %+v", event)
		}
	}
	pending, err := st.GetPendingApproval(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("pending approval after second command: %v", err)
	}
	if pending.ID != firstInterrupt.ApprovalID {
		t.Fatalf("pending approval = %q, want original %q", pending.ID, firstInterrupt.ApprovalID)
	}
	doneEvent(t, second)
}

func TestApprovalMissingApprovalIsRejected(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除。", nil),
	}}
	handler, _ := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除"}`).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	failure := errorEvent(t, parseSSE(t, postResume(t, handler, sessionID, "missing-approval", "approve", "").Body.String()))
	if failure.Code != 400 || !strings.Contains(failure.Message, "approval not found") {
		t.Fatalf("missing approval error = %+v", failure)
	}
}
