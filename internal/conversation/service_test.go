package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
	worktool "eino-agent/internal/tool"
)

type fakeChatter struct {
	mu       sync.Mutex
	chatFn   func(ctx context.Context, history []*schema.Message, input string) (string, error)
	streamFn func(ctx context.Context, history []*schema.Message, input string, emit func(worktool.Event) error) error
	resumeFn func(ctx context.Context, checkpointID, interruptID string, decision worktool.ApprovalDecision, emit func(worktool.Event) error) error

	histories [][]*schema.Message
	inputs    []string
	decisions []worktool.ApprovalDecision
	resumes   int
}

func (f *fakeChatter) Chat(ctx context.Context, input string) (string, error) {
	return f.ChatWithHistory(ctx, nil, input)
}

func (f *fakeChatter) Stream(ctx context.Context, input string, emit func(worktool.Event) error) error {
	return f.StreamWithHistory(ctx, nil, input, emit)
}

func (f *fakeChatter) ChatWithHistory(ctx context.Context, history []*schema.Message, input string) (string, error) {
	f.mu.Lock()
	f.histories = append(f.histories, history)
	f.inputs = append(f.inputs, input)
	f.mu.Unlock()
	if f.chatFn == nil {
		return "回复", nil
	}
	return f.chatFn(ctx, history, input)
}

func (f *fakeChatter) StreamWithHistory(ctx context.Context, history []*schema.Message, input string, emit func(worktool.Event) error) error {
	f.mu.Lock()
	f.histories = append(f.histories, history)
	f.inputs = append(f.inputs, input)
	f.mu.Unlock()
	if f.streamFn != nil {
		return f.streamFn(ctx, history, input, emit)
	}
	// Chat runs through the streaming runner, so a fake with only chatFn set
	// still has to answer streamed turns.
	if f.chatFn != nil {
		reply, err := f.chatFn(ctx, history, input)
		if err != nil {
			return err
		}
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: reply})
	}
	return emit(worktool.Event{Kind: worktool.EventDelta, Content: "回复"})
}

func (f *fakeChatter) ResumeStream(ctx context.Context, checkpointID, interruptID string, decision worktool.ApprovalDecision, emit func(worktool.Event) error) error {
	f.mu.Lock()
	f.resumes++
	f.decisions = append(f.decisions, decision)
	f.mu.Unlock()
	if f.resumeFn == nil {
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: "已恢复"})
	}
	return f.resumeFn(ctx, checkpointID, interruptID, decision, emit)
}

func newTestService(t *testing.T) (*Service, *store.Store, *fakeChatter) {
	t.Helper()
	st, err := store.Open(":memory:", time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	chatter := &fakeChatter{}
	svc, err := New(st, chatter, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc, st, chatter
}

type eventRecorder struct {
	events []StreamEvent
}

func (r *eventRecorder) sink(event StreamEvent) error {
	r.events = append(r.events, event)
	return nil
}

func TestNewValidatesDependencies(t *testing.T) {
	if _, err := New(nil, &fakeChatter{}, nil); err == nil {
		t.Fatal("New accepted a nil store")
	}
	st, err := store.Open(":memory:", time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if _, err := New(st, nil, nil); err == nil {
		t.Fatal("New accepted a nil chatter")
	}

	svc, err := New(st, &fakeChatter{}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if svc.historyLimit != defaultHistoryLimit {
		t.Fatalf("historyLimit = %d, want %d", svc.historyLimit, defaultHistoryLimit)
	}
	svc, err = New(st, &fakeChatter{}, nil, 5)
	if err != nil {
		t.Fatalf("New with limit: %v", err)
	}
	if svc.historyLimit != 5 {
		t.Fatalf("historyLimit = %d, want 5", svc.historyLimit)
	}
	svc, err = New(st, &fakeChatter{}, nil, 0)
	if err != nil {
		t.Fatalf("New with zero limit: %v", err)
	}
	if svc.historyLimit != defaultHistoryLimit {
		t.Fatalf("historyLimit = %d, want default", svc.historyLimit)
	}
}

func TestChatValidatesAndPersists(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)

	if _, err := svc.Chat(ctx, ChatInput{Content: "  "}); !errors.Is(err, ErrEmptyContent) {
		t.Fatalf("empty content error = %v, want ErrEmptyContent", err)
	}
	if _, err := svc.Chat(ctx, ChatInput{Content: strings.Repeat("x", maxContentRunes+1)}); !errors.Is(err, ErrContentTooLong) {
		t.Fatalf("long content error = %v, want ErrContentTooLong", err)
	}

	chatter.chatFn = func(_ context.Context, history []*schema.Message, input string) (string, error) {
		return "你好", nil
	}
	out, err := svc.Chat(ctx, ChatInput{
		UserID:      " user-1 ",
		Content:     "  hello  world  ",
		ProjectPath: "/workspace/demo",
		Profile:     &store.ProfileInput{UserType: "student", CurrentTopic: "切片"},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if out.Content != "你好" || out.SessionID == "" || out.MessageID == "" {
		t.Fatalf("unexpected output: %+v", out)
	}
	session, err := st.GetSession(ctx, out.SessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if session.Title != "hello world" || session.UserID != "user-1" {
		t.Fatalf("unexpected session: %+v", session)
	}
	messages, err := st.ListMessages(ctx, out.SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].Role != store.RoleUser || messages[1].Role != store.RoleAssistant {
		t.Fatalf("unexpected messages: %+v", messages)
	}
	if messages[0].Content != "  hello  world  " || messages[1].Content != "你好" {
		t.Fatalf("unexpected message contents: %+v", messages)
	}
	if len(chatter.histories[0]) == 0 || chatter.histories[0][0].Role != schema.System {
		t.Fatalf("first history missing system prompt: %+v", chatter.histories[0])
	}
	if !strings.Contains(chatter.histories[0][0].Content, "用户类型：student") ||
		!strings.Contains(chatter.histories[0][0].Content, "当前项目路径：/workspace/demo") {
		t.Fatalf("system prompt = %q", chatter.histories[0][0].Content)
	}

	// A second turn on the same session sees the first exchange and keeps the title.
	if _, err := svc.Chat(ctx, ChatInput{UserID: "user-1", SessionID: out.SessionID, Content: "继续"}); err != nil {
		t.Fatalf("Chat second turn: %v", err)
	}
	lastHistory := chatter.histories[len(chatter.histories)-1]
	if len(lastHistory) != 3 {
		t.Fatalf("second history length = %d, want 3", len(lastHistory))
	}
	session, _ = st.GetSession(ctx, out.SessionID)
	if session.Title != "hello world" {
		t.Fatalf("title changed to %q", session.Title)
	}

	if _, err := svc.Chat(ctx, ChatInput{SessionID: "missing", Content: "x"}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("missing session error = %v, want ErrSessionNotFound", err)
	}
	foreign, err := st.CreateSession(ctx, "other-user", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.Chat(ctx, ChatInput{UserID: "user-1", SessionID: foreign.ID, Content: "x"}); !errors.Is(err, ErrSessionForbidden) {
		t.Fatalf("foreign session error = %v, want ErrSessionForbidden", err)
	}
}

func TestChatKeepsUserMessageWhenModelFails(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	chatter.chatFn = func(context.Context, []*schema.Message, string) (string, error) {
		return "", errors.New("boom")
	}

	_, err := svc.Chat(ctx, ChatInput{UserID: "user-1", Content: "问题"})
	if err == nil || !strings.Contains(err.Error(), "chat:") {
		t.Fatalf("Chat error = %v, want wrapped model error", err)
	}
	sessions, err := st.ListSessions(ctx, "user-1")
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions = %v, %v", sessions, err)
	}
	messages, err := st.ListMessages(ctx, sessions[0].ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want only the user turn", messages)
	}
}

func TestChatStopsForApprovalWithoutSavingReply(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	chatter.streamFn = func(_ context.Context, _ []*schema.Message, _ string, emit func(worktool.Event) error) error {
		if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: "先执行"}); err != nil {
			return err
		}
		if err := emit(worktool.Event{
			Kind:         worktool.EventInterrupt,
			ApprovalID:   "approval-1",
			CheckpointID: "checkpoint-1",
			InterruptID:  "interrupt-1",
			Name:         "terminal_exec",
			Arguments:    `{"command":"rm -rf marker.txt"}`,
			Reason:       "命令会删除文件",
		}); err != nil {
			return err
		}
		return errors.New("agent run interrupted for approval")
	}

	out, err := svc.Chat(ctx, ChatInput{UserID: "user-1", Content: "删除 marker.txt"})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if !out.Interrupted || out.MessageID != "" || out.Content != "" {
		t.Fatalf("output = %+v, want an interrupted turn without a reply", out)
	}
	want := ChatOutput{
		SessionID:    out.SessionID,
		Interrupted:  true,
		ApprovalID:   "approval-1",
		CheckpointID: "checkpoint-1",
		InterruptID:  "interrupt-1",
		ToolName:     "terminal_exec",
		Arguments:    `{"command":"rm -rf marker.txt"}`,
		Reason:       "命令会删除文件",
		// A request without telemetry still names the currency it would bill in.
		Usage: TurnUsage{Currency: "CNY"},
	}
	if *out != want {
		t.Fatalf("output = %+v, want %+v", *out, want)
	}
	if out.SessionID == "" {
		t.Fatal("interrupted output has no session id")
	}

	messages, err := st.ListMessages(ctx, out.SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want only the user turn", messages)
	}
}

func TestChatStreamEmitsEventsAndPersistsTimeline(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	chatter.streamFn = func(_ context.Context, history []*schema.Message, input string, emit func(worktool.Event) error) error {
		if len(history) != 1 {
			t.Fatalf("history length = %d, want 1", len(history))
		}
		if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: "你"}); err != nil {
			return err
		}
		if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: ""}); err != nil {
			return err
		}
		if err := emit(worktool.Event{Kind: worktool.EventObserve, AgentName: "repo_analyzer", Content: "观察"}); err != nil {
			return err
		}
		if err := emit(worktool.Event{Kind: worktool.EventToolCall, CallID: "c1", Name: "project_scan", Arguments: "{}"}); err != nil {
			return err
		}
		if err := emit(worktool.Event{Kind: worktool.EventToolResult, CallID: "c1", Name: "project_scan", Result: "ok", DurationMS: 12}); err != nil {
			return err
		}
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: "好"})
	}

	recorder := &eventRecorder{}
	err := svc.ChatStream(ctx, ChatInput{UserID: "user-1", Content: "问题", Profile: &store.ProfileInput{UserType: "student"}}, recorder.sink)
	events := recorder.events
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	wantTypes := []StreamEventType{EventReady, EventSession, EventProgress, EventProgress, EventDelta, EventObserve, EventToolCall, EventToolResult, EventDelta, EventDone}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %d, want %d: %+v", len(events), len(wantTypes), events)
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Fatalf("event %d type = %q, want %q", i, events[i].Type, want)
		}
	}
	if events[2].Stage != "prepare" || events[3].Stage != "run" {
		t.Fatalf("progress stages = %q, %q", events[2].Stage, events[3].Stage)
	}
	if events[4].Content != "你" || events[8].Content != "好" {
		t.Fatalf("delta contents = %q, %q", events[4].Content, events[8].Content)
	}
	done := events[len(events)-1]
	if done.MessageID == "" || done.SessionID == "" {
		t.Fatalf("done event = %+v", done)
	}

	messages, err := st.ListMessages(ctx, done.SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || messages[1].ID != done.MessageID || messages[1].Content != "你好" {
		t.Fatalf("messages = %+v", messages)
	}
	var timeline []map[string]any
	if err := json.Unmarshal([]byte(messages[1].RenderEvents), &timeline); err != nil {
		t.Fatalf("unmarshal render events: %v", err)
	}
	if len(timeline) != 8 {
		t.Fatalf("timeline length = %d, want 8", len(timeline))
	}
	if timeline[0]["type"] != "ready" || timeline[1]["type"] != "session" || timeline[7]["type"] != "done" {
		t.Fatalf("timeline = %+v", timeline)
	}
	if timeline[2]["type"] != "progress" || timeline[2]["stage"] != "prepare" || timeline[2]["message"] != "已加载会话上下文" {
		t.Fatalf("prepare progress event = %+v", timeline[2])
	}
	if timeline[4]["type"] != "observe" || timeline[4]["message"] != "观察" {
		t.Fatalf("observe event = %+v", timeline[4])
	}
}

func TestChatStreamErrors(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)

	if err := svc.ChatStream(ctx, ChatInput{Content: "x"}, nil); err == nil {
		t.Fatal("ChatStream accepted a nil sink")
	}

	events := &eventRecorder{}
	err := svc.ChatStream(ctx, ChatInput{Content: " "}, events.sink)
	if !errors.Is(err, ErrEmptyContent) {
		t.Fatalf("empty content error = %v, want ErrEmptyContent", err)
	}
	if len(events.events) != 2 || events.events[0].Type != EventReady || events.events[1].Type != EventError || !errors.Is(events.events[1].Err, ErrEmptyContent) {
		t.Fatalf("events = %+v", events.events)
	}

	chatter.streamFn = func(context.Context, []*schema.Message, string, func(worktool.Event) error) error {
		return errors.New("boom")
	}
	events = &eventRecorder{}
	err = svc.ChatStream(ctx, ChatInput{Content: "问题"}, events.sink)
	if err == nil || err.Error() != "boom" {
		t.Fatalf("model error = %v, want boom", err)
	}
	if len(events.events) < 3 || events.events[len(events.events)-1].Type != EventError {
		t.Fatalf("events = %+v", events.events)
	}
	sessions, _ := st.ListSessions(ctx, DemoUserID)
	messages, _ := st.ListMessages(ctx, sessions[0].ID)
	if len(messages) != 1 {
		t.Fatalf("messages = %+v, want only the user turn", messages)
	}

	chatter.streamFn = func(context.Context, []*schema.Message, string, func(worktool.Event) error) error {
		return nil
	}
	events = &eventRecorder{}
	if err := svc.ChatStream(ctx, ChatInput{Content: "问题"}, events.sink); err == nil {
		t.Fatal("ChatStream accepted an empty agent reply")
	}
	if events.events[len(events.events)-1].Type != EventError {
		t.Fatalf("events = %+v", events.events)
	}
}

func TestChatStreamInterruptAndCancellation(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)

	chatter.streamFn = func(_ context.Context, _ []*schema.Message, _ string, emit func(worktool.Event) error) error {
		return emit(worktool.Event{
			Kind:         worktool.EventInterrupt,
			ApprovalID:   "a1",
			CheckpointID: "cp1",
			InterruptID:  "i1",
			Name:         "terminal_exec",
			Arguments:    "{}",
			Reason:       "需要审批",
		})
	}
	events := &eventRecorder{}
	if err := svc.ChatStream(ctx, ChatInput{UserID: "user-1", Content: "执行"}, events.sink); err != nil {
		t.Fatalf("ChatStream interrupt: %v", err)
	}
	last := events.events[len(events.events)-1]
	if last.Type != EventInterrupt || last.ApprovalID != "a1" || last.CheckpointID != "cp1" {
		t.Fatalf("last event = %+v", last)
	}
	sessions, _ := st.ListSessions(ctx, "user-1")
	messages, _ := st.ListMessages(ctx, sessions[0].ID)
	if len(messages) != 1 {
		t.Fatalf("messages = %+v, want no assistant message", messages)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	chatter.streamFn = func(context.Context, []*schema.Message, string, func(worktool.Event) error) error {
		cancel()
		return context.Canceled
	}
	events = &eventRecorder{}
	if err := svc.ChatStream(cancelCtx, ChatInput{Content: "x"}, events.sink); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v, want context.Canceled", err)
	}
	if len(events.events) != 4 || events.events[1].Type != EventSession || events.events[3].Stage != "run" {
		t.Fatalf("cancel events = %+v", events.events)
	}

	if err := svc.ChatStream(ctx, ChatInput{Content: "x"}, func(StreamEvent) error { return errors.New("sink") }); err == nil {
		t.Fatal("ChatStream ignored a sink failure")
	}
}

func TestResumeValidatesDecision(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	session, err := st.CreateSession(ctx, DemoUserID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	valid := ResumeInput{SessionID: session.ID, ApprovalID: "a", Decision: "approve"}

	cases := []struct {
		name  string
		input ResumeInput
		want  error
	}{
		{"missing session", ResumeInput{ApprovalID: "a", Decision: "approve"}, ErrSessionNotFound},
		{"missing approval", ResumeInput{SessionID: session.ID, Decision: "approve"}, ErrApprovalNotFound},
		{"bad decision", ResumeInput{SessionID: session.ID, ApprovalID: "a", Decision: "maybe"}, ErrInvalidDecision},
		{"long comment", ResumeInput{SessionID: session.ID, ApprovalID: "a", Decision: "approve", Comment: strings.Repeat("好", maxCommentRunes+1)}, ErrCommentTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := &eventRecorder{}
			err := svc.Resume(ctx, tc.input, events.sink)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if len(events.events) != 2 || events.events[1].Type != EventError {
				t.Fatalf("events = %+v", events.events)
			}
		})
	}
	if err := svc.Resume(ctx, valid, nil); err == nil {
		t.Fatal("Resume accepted a nil sink")
	}
}

func TestResumeApprovalGuards(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)

	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := st.CreateSession(ctx, "other-user", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	foreignApproval := &store.Approval{SessionID: other.ID, CheckpointID: "cp", ToolName: "terminal_exec"}
	if err := st.CreateApproval(ctx, foreignApproval); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := st.SetApprovalInterrupt(ctx, foreignApproval.ID, "i1"); err != nil {
		t.Fatalf("SetApprovalInterrupt: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, "cp", []byte("x")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	events := &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: foreignApproval.ID, Decision: "approve"}, events.sink); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("foreign approval error = %v, want ErrApprovalForbidden; events=%+v", err, events.events)
	}

	approval := &store.Approval{SessionID: session.ID, CheckpointID: "missing", ToolName: "terminal_exec"}
	if err := st.CreateApproval(ctx, approval); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := st.SetApprovalInterrupt(ctx, approval.ID, "i1"); err != nil {
		t.Fatalf("SetApprovalInterrupt: %v", err)
	}
	events = &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: approval.ID, Decision: "approve"}, events.sink); !errors.Is(err, ErrCheckpointMissing) {
		t.Fatalf("missing checkpoint error = %v, want ErrCheckpointMissing; events=%+v", err, events.events)
	}

	if _, err := st.ResolveApproval(ctx, approval.ID, store.ApprovalRejected, "", ""); err != nil {
		t.Fatalf("ResolveApproval: %v", err)
	}
	events = &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: approval.ID, Decision: "approve"}, events.sink); !errors.Is(err, ErrApprovalResolved) {
		t.Fatalf("resolved approval error = %v, want ErrApprovalResolved", err)
	}

	notReady := &store.Approval{SessionID: session.ID, CheckpointID: "cp", ToolName: "terminal_exec"}
	if err := st.CreateApproval(ctx, notReady); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	events = &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: notReady.ID, Decision: "approve"}, events.sink); !errors.Is(err, ErrApprovalNotReady) {
		t.Fatalf("not ready error = %v, want ErrApprovalNotReady", err)
	}
}

func preparedResume(t *testing.T, st *store.Store) (*store.Session, *store.Approval) {
	t.Helper()
	ctx := context.Background()
	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	approval := &store.Approval{SessionID: session.ID, CheckpointID: "cp-" + session.ID, ToolName: "terminal_exec", Arguments: "{}"}
	if err := st.CreateApproval(ctx, approval); err != nil {
		t.Fatalf("CreateApproval: %v", err)
	}
	if err := st.SetApprovalInterrupt(ctx, approval.ID, "i-1"); err != nil {
		t.Fatalf("SetApprovalInterrupt: %v", err)
	}
	if err := st.SaveCheckpoint(ctx, approval.CheckpointID, []byte("checkpoint")); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	return session, approval
}

func TestResumeApprovePersistsReply(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	session, approval := preparedResume(t, st)

	chatter.resumeFn = func(_ context.Context, checkpointID, interruptID string, decision worktool.ApprovalDecision, emit func(worktool.Event) error) error {
		if checkpointID != approval.CheckpointID || interruptID != "i-1" {
			t.Fatalf("resume args = %q, %q", checkpointID, interruptID)
		}
		if decision.Decision != "approve" || decision.Comment != "确认" {
			t.Fatalf("decision = %+v", decision)
		}
		if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: "已执行"}); err != nil {
			return err
		}
		return emit(worktool.Event{Kind: worktool.EventToolResult, CallID: "c1", Name: "terminal_exec", Result: "ok", DurationMS: 3})
	}

	recorder := &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: approval.ID, Decision: "approve", Comment: " 确认 "}, recorder.sink); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	events := recorder.events
	wantTypes := []StreamEventType{EventReady, EventSession, EventProgress, EventDelta, EventToolResult, EventDone}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %+v", events)
	}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Fatalf("event %d type = %q, want %q", i, events[i].Type, want)
		}
	}
	done := events[len(events)-1]
	if done.MessageID == "" || done.SessionID != session.ID {
		t.Fatalf("done event = %+v", done)
	}
	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 || messages[0].ID != done.MessageID || messages[0].Content != "已执行" {
		t.Fatalf("messages = %+v", messages)
	}
	stored, err := st.GetApproval(ctx, approval.ID)
	if err != nil {
		t.Fatalf("GetApproval: %v", err)
	}
	if stored.Status != store.ApprovalApproved || stored.Comment != "确认" {
		t.Fatalf("approval = %+v", stored)
	}
	if _, found, _ := st.LoadCheckpoint(ctx, approval.CheckpointID); found {
		t.Fatal("checkpoint was not deleted after resume")
	}
}

func TestResumeRejectAndInterrupt(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	session, approval := preparedResume(t, st)

	chatter.resumeFn = func(_ context.Context, _, _ string, decision worktool.ApprovalDecision, emit func(worktool.Event) error) error {
		if decision.Decision != "reject" {
			t.Fatalf("decision = %q, want reject", decision.Decision)
		}
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: "已拒绝"})
	}
	recorder := &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: approval.ID, Decision: " reject "}, recorder.sink); err != nil {
		t.Fatalf("Resume reject: %v", err)
	}
	events := recorder.events
	if events[len(events)-1].Type != EventDone {
		t.Fatalf("events = %+v", events)
	}
	stored, _ := st.GetApproval(ctx, approval.ID)
	if stored.Status != store.ApprovalRejected || stored.Result != "用户拒绝执行" {
		t.Fatalf("approval = %+v", stored)
	}

	session2, approval2 := preparedResume(t, st)
	chatter.resumeFn = func(_ context.Context, _, _ string, _ worktool.ApprovalDecision, emit func(worktool.Event) error) error {
		return emit(worktool.Event{Kind: worktool.EventInterrupt, ApprovalID: "a2", CheckpointID: "cp2", InterruptID: "i2", Name: "terminal_exec"})
	}
	recorder = &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session2.ID, ApprovalID: approval2.ID, Decision: "approve"}, recorder.sink); err != nil {
		t.Fatalf("Resume second interrupt: %v", err)
	}
	events = recorder.events
	if events[len(events)-1].Type != EventInterrupt {
		t.Fatalf("events = %+v", events)
	}
	messages, _ := st.ListMessages(ctx, session2.ID)
	if len(messages) != 0 {
		t.Fatalf("messages = %+v, want none after a second interrupt", messages)
	}
}

func TestResumeAgentFailures(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)

	session, approval := preparedResume(t, st)
	chatter.resumeFn = func(context.Context, string, string, worktool.ApprovalDecision, func(worktool.Event) error) error {
		return errors.New("boom")
	}
	events := &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session.ID, ApprovalID: approval.ID, Decision: "approve"}, events.sink); err == nil || err.Error() != "boom" {
		t.Fatalf("Resume error = %v, want boom", err)
	}
	if events.events[len(events.events)-1].Type != EventError {
		t.Fatalf("events = %+v", events.events)
	}

	session2, approval2 := preparedResume(t, st)
	chatter.resumeFn = func(context.Context, string, string, worktool.ApprovalDecision, func(worktool.Event) error) error {
		return nil
	}
	events = &eventRecorder{}
	if err := svc.Resume(ctx, ResumeInput{UserID: "user-1", SessionID: session2.ID, ApprovalID: approval2.ID, Decision: "approve"}, events.sink); err == nil {
		t.Fatal("Resume accepted an empty agent reply")
	}
	if events.events[len(events.events)-1].Type != EventError {
		t.Fatalf("events = %+v", events.events)
	}
}

func TestSessionListingAndDeletion(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)

	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := st.AppendMessage(ctx, session.ID, store.RoleUser, "你好"); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if _, err := st.AppendMessage(ctx, session.ID, store.RoleAssistant, "回复"); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	page, err := svc.ListSessions(ctx, "user-1", 10, 0)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(page.Items) != 1 || page.NextOffset != 1 || page.HasMore {
		t.Fatalf("page = %+v", page)
	}
	if _, err := svc.ListSessions(ctx, "user-1", 0, 0); err == nil {
		t.Fatal("ListSessions accepted a zero limit")
	}

	if _, err := svc.GetSession(ctx, "user-1", ""); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("empty id error = %v, want ErrSessionNotFound", err)
	}
	if _, err := svc.GetSession(ctx, "other", session.ID); !errors.Is(err, ErrSessionForbidden) {
		t.Fatalf("foreign session error = %v, want ErrSessionForbidden", err)
	}
	got, err := svc.GetSession(ctx, "user-1", session.ID)
	if err != nil || got.ID != session.ID {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}

	messages, err := svc.ListMessages(ctx, "user-1", session.ID, 1, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages.Items) != 1 || !messages.HasMore || messages.NextOffset != 1 {
		t.Fatalf("message page = %+v", messages)
	}
	if _, err := svc.ListMessages(ctx, "other", session.ID, 1, 0); !errors.Is(err, ErrSessionForbidden) {
		t.Fatalf("foreign messages error = %v, want ErrSessionForbidden", err)
	}

	if err := svc.DeleteSession(ctx, "other", session.ID); !errors.Is(err, ErrSessionForbidden) {
		t.Fatalf("foreign delete error = %v, want ErrSessionForbidden", err)
	}
	if err := svc.DeleteSession(ctx, "user-1", session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := svc.GetSession(ctx, "user-1", session.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("GetSession after delete error = %v, want ErrSessionNotFound", err)
	}
	if err := svc.DeleteSession(ctx, "user-1", session.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("DeleteSession twice error = %v, want ErrSessionNotFound", err)
	}
}

func TestHistoryAndTitleHelpers(t *testing.T) {
	history := historyMessages([]store.Message{
		{Role: store.RoleUser, Content: "问题"},
		{Role: store.RoleAssistant, Content: "回答"},
	}, &store.Profile{
		UserType:         "student",
		SkillLevel:       "beginner",
		GoalType:         "exam",
		PurchasedCourses: []string{"go-101", "sql"},
		CurrentTopic:     "切片",
		CurrentStage:     "练习",
	}, " /workspace/demo ")
	if len(history) != 3 {
		t.Fatalf("history length = %d, want 3", len(history))
	}
	if history[0].Role != schema.System || !strings.Contains(history[0].Content, "用户画像：") ||
		!strings.Contains(history[0].Content, "已购课程：go-101、sql") ||
		!strings.Contains(history[0].Content, "当前项目路径：/workspace/demo") {
		t.Fatalf("system message = %q", history[0].Content)
	}
	if history[1].Role != schema.User || history[2].Role != schema.Assistant {
		t.Fatalf("history roles = %v, %v", history[1].Role, history[2].Role)
	}

	if profilePrompt(nil) != "" || profilePrompt(&store.Profile{}) != "" || projectPathPrompt("  ") != "" {
		t.Fatal("empty profile/path produced a prompt")
	}
	if got := titleFromContent("  多个\t空白\n字符  "); got != "多个 空白 字符" {
		t.Fatalf("title = %q", got)
	}
	long := strings.Repeat("字", 50)
	if got := titleFromContent(long); len([]rune(got)) != 40 {
		t.Fatalf("long title runes = %d, want 40", len([]rune(got)))
	}
}

func TestStreamCollectorEventMapping(t *testing.T) {
	collector := &streamCollector{}
	var events []StreamEvent
	sink := func(event StreamEvent) error {
		events = append(events, event)
		return nil
	}
	emit := collector.emit(sink)

	if err := emit(worktool.Event{Kind: "unknown", Content: "ignored"}); err != nil {
		t.Fatalf("unknown event: %v", err)
	}
	if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: ""}); err != nil {
		t.Fatalf("empty delta: %v", err)
	}
	if err := emit(worktool.Event{Kind: worktool.EventDelta, Content: "文"}); err != nil {
		t.Fatalf("delta: %v", err)
	}
	if err := emit(worktool.Event{Kind: worktool.EventToolResult, CallID: "c1", Name: "n", Result: "r", DurationMS: 9, Truncated: true, Code: 7}); err != nil {
		t.Fatalf("tool result: %v", err)
	}
	if err := emit(worktool.Event{Kind: worktool.EventInterrupt, ApprovalID: "a1", Reason: "r"}); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if len(events) != 3 || events[0].Type != EventDelta || events[1].Type != EventToolResult || events[2].Type != EventInterrupt {
		t.Fatalf("events = %+v", events)
	}
	if events[1].DurationMS != 9 || !events[1].Truncated || events[1].Code != 7 {
		t.Fatalf("tool result mapping = %+v", events[1])
	}
	if !collector.interrupted || collector.reply.String() != "文" {
		t.Fatalf("collector state = %+v", collector)
	}

	failing := collector.emit(func(StreamEvent) error { return errors.New("sink") })
	if err := failing(worktool.Event{Kind: worktool.EventDelta, Content: "x"}); err == nil {
		t.Fatal("emit ignored a sink failure")
	}
	if err := failing(worktool.Event{Kind: worktool.EventInterrupt}); err == nil {
		t.Fatal("interrupt emit ignored a sink failure")
	}
}

func TestRenderEventsFor(t *testing.T) {
	session := &store.Session{ID: "s1", Title: "标题"}
	data, err := renderEventsFor(" s1 ", session, "m1", []StreamEvent{
		{Type: EventObserve, AgentName: "repo_analyzer", Content: "观察"},
		{Type: EventToolResult, CallID: "c1", Name: "project_scan", Result: "ok", DurationMS: 4, Truncated: true, Code: 2},
		{Type: EventInterrupt, ApprovalID: "a1", CheckpointID: "cp1", InterruptID: "i1", ToolName: "terminal_exec", Reason: "需要审批"},
	})
	if err != nil {
		t.Fatalf("renderEventsFor: %v", err)
	}
	var timeline []map[string]any
	if err := json.Unmarshal([]byte(data), &timeline); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(timeline) != 6 {
		t.Fatalf("timeline = %+v", timeline)
	}
	if timeline[0]["type"] != "ready" || timeline[1]["type"] != "session" || timeline[5]["type"] != "done" {
		t.Fatalf("timeline = %+v", timeline)
	}
	if timeline[2]["agent_name"] != "repo_analyzer" || timeline[2]["message"] != "观察" {
		t.Fatalf("observe = %+v", timeline[2])
	}
	if timeline[3]["duration_ms"].(float64) != 4 || timeline[3]["truncated"] != true {
		t.Fatalf("tool result = %+v", timeline[3])
	}
	if timeline[4]["approval_id"] != "a1" || timeline[4]["interrupt_id"] != "i1" || timeline[4]["tool_name"] != "terminal_exec" {
		t.Fatalf("interrupt = %+v", timeline[4])
	}
	if timeline[5]["message_id"] != "m1" {
		t.Fatalf("done = %+v", timeline[5])
	}
}

func TestDefaultUserIDAndSinkFailures(t *testing.T) {
	if defaultUserID("  ") != DemoUserID || defaultUserID("u") != "u" {
		t.Fatal("defaultUserID is inconsistent")
	}
	svc, _, _ := newTestService(t)
	err := svc.streamFailure(func(StreamEvent) error { return errors.New("sink") }, ErrEmptyContent)
	if err == nil || !strings.Contains(err.Error(), "emit error event") {
		t.Fatalf("streamFailure error = %v", err)
	}
}

func TestChatSerializesTurnsOnSameSession(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	session, err := st.CreateSession(ctx, DemoUserID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var callsMu sync.Mutex
	calls := 0
	chatter.streamFn = func(ctx context.Context, _ []*schema.Message, input string, emit func(worktool.Event) error) error {
		callsMu.Lock()
		calls++
		call := calls
		callsMu.Unlock()
		if call == 1 {
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: "reply-" + input})
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.Chat(ctx, ChatInput{SessionID: session.ID, Content: "first"})
		firstDone <- err
	}()
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("first turn did not start")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := svc.Chat(ctx, ChatInput{SessionID: session.ID, Content: "second"})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("second turn completed before the first was released: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("first Chat: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second Chat: %v", err)
	}

	chatter.mu.Lock()
	histories := append([][]*schema.Message(nil), chatter.histories...)
	chatter.mu.Unlock()
	if len(histories) != 2 {
		t.Fatalf("model calls = %d, want 2", len(histories))
	}
	// The second turn must see the first assistant reply; otherwise both turns
	// read history before either wrote.
	if len(histories[1]) != 2 || histories[1][1].Content != "reply-first" {
		t.Fatalf("second history = %+v, want first exchange", histories[1])
	}

	messages, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("messages = %+v, want 4", messages)
	}
	if messages[1].Content != "reply-first" || messages[3].Content != "reply-second" {
		t.Fatalf("assistant messages = %q, %q", messages[1].Content, messages[3].Content)
	}
}

func TestChatReplaysIdempotentTurn(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	var callsMu sync.Mutex
	calls := 0
	chatter.chatFn = func(context.Context, []*schema.Message, string) (string, error) {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		return "reply", nil
	}

	input := ChatInput{UserID: "user-1", Content: "hello", IdempotencyKey: "key-1"}
	first, err := svc.Chat(ctx, input)
	if err != nil {
		t.Fatalf("first Chat: %v", err)
	}
	second, err := svc.Chat(ctx, input)
	if err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if second.MessageID != first.MessageID || second.Content != first.Content || second.SessionID != first.SessionID {
		t.Fatalf("replay = %+v, want %+v", second, first)
	}

	callsMu.Lock()
	gotCalls := calls
	callsMu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("model calls = %d, want 1", gotCalls)
	}
	messages, err := st.ListMessages(ctx, first.SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %+v, want one turn", messages)
	}

	if _, err := svc.Chat(ctx, ChatInput{UserID: "user-1", Content: "different", IdempotencyKey: "key-1"}); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatalf("mismatch error = %v, want ErrIdempotencyMismatch", err)
	}
	if _, err := svc.Chat(ctx, ChatInput{UserID: "user-1", Content: "x", IdempotencyKey: strings.Repeat("k", maxIdempotencyKeyRunes+1)}); !errors.Is(err, ErrIdempotencyKeyTooLong) {
		t.Fatalf("long key error = %v, want ErrIdempotencyKeyTooLong", err)
	}

	third, err := svc.Chat(ctx, ChatInput{UserID: "user-1", SessionID: first.SessionID, Content: "next", IdempotencyKey: "key-2"})
	if err != nil {
		t.Fatalf("third Chat: %v", err)
	}
	if third.MessageID == first.MessageID {
		t.Fatal("different idempotency keys reused the same assistant message")
	}
	messages, err = st.ListMessages(ctx, first.SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("messages after different key = %+v, want 4", messages)
	}
}

func TestChatStreamReplaysIdempotentTurn(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	var callsMu sync.Mutex
	calls := 0
	chatter.streamFn = func(_ context.Context, _ []*schema.Message, _ string, emit func(worktool.Event) error) error {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		return emit(worktool.Event{Kind: worktool.EventDelta, Content: "streamed"})
	}

	input := ChatInput{UserID: "user-1", Content: "hello", IdempotencyKey: "stream-1"}
	first := &eventRecorder{}
	if err := svc.ChatStream(ctx, input, first.sink); err != nil {
		t.Fatalf("first ChatStream: %v", err)
	}
	second := &eventRecorder{}
	if err := svc.ChatStream(ctx, input, second.sink); err != nil {
		t.Fatalf("second ChatStream: %v", err)
	}

	callsMu.Lock()
	gotCalls := calls
	callsMu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("model calls = %d, want 1", gotCalls)
	}
	if len(second.events) != 4 {
		t.Fatalf("replay events = %+v, want ready/session/delta/done", second.events)
	}
	wantTypes := []StreamEventType{EventReady, EventSession, EventDelta, EventDone}
	for i, want := range wantTypes {
		if second.events[i].Type != want {
			t.Fatalf("event %d type = %q, want %q", i, second.events[i].Type, want)
		}
	}
	if second.events[2].Content != "streamed" || second.events[3].MessageID == "" {
		t.Fatalf("replay payload = %+v", second.events)
	}

	messages, err := st.ListMessages(ctx, second.events[1].SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 2 || second.events[3].MessageID != messages[1].ID {
		t.Fatalf("messages = %+v, done = %+v", messages, second.events[3])
	}
}

func TestChatStreamReplaysInterruptedTurn(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	var callsMu sync.Mutex
	calls := 0
	chatter.streamFn = func(_ context.Context, _ []*schema.Message, _ string, emit func(worktool.Event) error) error {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		if err := emit(worktool.Event{
			Kind:         worktool.EventInterrupt,
			ApprovalID:   "approval-1",
			CheckpointID: "checkpoint-1",
			InterruptID:  "interrupt-1",
			Name:         "terminal_exec",
			Arguments:    `{"command":"rm -rf marker.txt"}`,
			Reason:       "命令会删除文件",
		}); err != nil {
			return err
		}
		return errors.New("agent run interrupted for approval")
	}

	input := ChatInput{UserID: "user-1", Content: "删除", IdempotencyKey: "interrupt-1"}
	first := &eventRecorder{}
	if err := svc.ChatStream(ctx, input, first.sink); err != nil {
		t.Fatalf("first ChatStream: %v", err)
	}
	second := &eventRecorder{}
	if err := svc.ChatStream(ctx, input, second.sink); err != nil {
		t.Fatalf("second ChatStream: %v", err)
	}

	callsMu.Lock()
	gotCalls := calls
	callsMu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("model calls = %d, want 1", gotCalls)
	}
	if len(second.events) != 3 {
		t.Fatalf("replay events = %+v, want ready/session/interrupt", second.events)
	}
	last := second.events[len(second.events)-1]
	if last.Type != EventInterrupt || last.ApprovalID != "approval-1" ||
		last.CheckpointID != "checkpoint-1" || last.InterruptID != "interrupt-1" {
		t.Fatalf("replayed interrupt = %+v", last)
	}
	messages, err := st.ListMessages(ctx, second.events[1].SessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(messages) != 1 || messages[0].Role != store.RoleUser {
		t.Fatalf("messages = %+v, want only the user turn", messages)
	}
}

// TestAppendNoticeLandsInHistory: an asynchronous job result must be readable by
// the session's next turn, which is what "the result returns to the session"
// means concretely.
func TestAppendNoticeLandsInHistory(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	session, err := st.CreateSession(ctx, DemoUserID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := svc.AppendNotice(ctx, session.ID, "后台作业完成：连接池上限已调整。"); err != nil {
		t.Fatalf("AppendNotice: %v", err)
	}
	page, err := svc.ListMessages(ctx, DemoUserID, session.ID, 10, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("messages = %d, want the notice", len(page.Items))
	}
	if page.Items[0].Role != RoleAssistant {
		t.Fatalf("role = %q, want assistant", page.Items[0].Role)
	}
	if !strings.Contains(page.Items[0].Content, "连接池上限已调整") {
		t.Fatalf("content = %q", page.Items[0].Content)
	}

	if err := svc.AppendNotice(ctx, "", "x"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("empty session id error = %v, want ErrSessionNotFound", err)
	}
	if err := svc.AppendNotice(ctx, session.ID, "   "); err != nil {
		t.Fatalf("blank content should be a no-op, got %v", err)
	}
}
