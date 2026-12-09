package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
	worktool "eino-agent/internal/tool"
)

type stubModel struct {
	reply string
}

type namedBaseTool struct{ name string }

func (n namedBaseTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: n.name}, nil
}

func TestHasAnyToolNamed(t *testing.T) {
	tools := []einoTool.BaseTool{namedBaseTool{name: "db_schema"}, namedBaseTool{name: "db_query"}}
	if hasAnyToolNamed(context.Background(), tools, "project_scan", "project_search", "read_files") {
		t.Fatal("DB-only toolset matched workspace tools")
	}
	if !hasAnyToolNamed(context.Background(), tools, "db_query") {
		t.Fatal("failed to match an existing tool name")
	}
	if hasAnyToolNamed(context.Background(), nil, "db_query") {
		t.Fatal("empty toolset matched")
	}
}

func (m *stubModel) Generate(context.Context, []*schema.Message, ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage(m.reply, nil), nil
}

func (m *stubModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage(m.reply, nil)}), nil
}

type stubApprovals struct {
	created     *store.Approval
	interruptID string
	finished    store.ApprovalStatus
	finishCalls int
	pendingErr  error
	createErr   error
	setErr      error
	finishErr   error
}

func (s *stubApprovals) CreateApproval(_ context.Context, approval *store.Approval) error {
	if s.createErr != nil {
		return s.createErr
	}
	if approval.ID == "" {
		approval.ID = "approval-1"
	}
	s.created = approval
	return nil
}

func (s *stubApprovals) GetPendingApproval(context.Context, string) (*store.Approval, error) {
	if s.pendingErr != nil {
		return nil, s.pendingErr
	}
	return nil, store.ErrNotFound
}

func (s *stubApprovals) SetApprovalInterrupt(_ context.Context, _, interruptID string) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.interruptID = interruptID
	return nil
}

func (s *stubApprovals) FinishApproval(_ context.Context, _ string, status store.ApprovalStatus, _ string) (bool, error) {
	if s.finishErr != nil {
		return false, s.finishErr
	}
	s.finishCalls++
	s.finished = status
	return s.finishCalls == 1, nil
}

type stubCheckpoints struct{}

func (stubCheckpoints) Get(context.Context, string) ([]byte, bool, error) { return nil, false, nil }
func (stubCheckpoints) Set(context.Context, string, []byte) error         { return nil }

func TestNewValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := New(ctx, nil, "x", 3); err == nil {
		t.Fatal("New accepted a nil model")
	}
	if _, err := New(ctx, &stubModel{}, "x", 0); err == nil {
		t.Fatal("New accepted zero iterations")
	}
	if _, err := NewWithSubAgentsAndOptions(ctx, &stubModel{}, "x", 3, nil, Options{CheckPointStore: stubCheckpoints{}}); err == nil {
		t.Fatal("New accepted a checkpoint store without an approval store")
	}
	if _, err := NewWithSubAgentsAndOptions(ctx, &stubModel{}, "x", 3, nil, Options{ApprovalStore: &stubApprovals{}}); err == nil {
		t.Fatal("New accepted an approval store without a checkpoint store")
	}

	cases := []SubAgent{
		{Description: "d", Instruction: "i", MaxIterations: 3},
		{Name: "n", Instruction: "i", MaxIterations: 3},
		{Name: "n", Description: "d", MaxIterations: 3},
		{Name: "n", Description: "d", Instruction: "i"},
	}
	for _, sub := range cases {
		if err := validateSubAgent(sub); err == nil {
			t.Fatalf("validateSubAgent accepted %+v", sub)
		}
	}
	if err := validateSubAgent(SubAgent{Name: "n", Description: "d", Instruction: "i", MaxIterations: 1}); err != nil {
		t.Fatalf("validateSubAgent: %v", err)
	}

	a, err := NewWithSubAgents(ctx, &stubModel{}, "instruction", 4, nil,
		SubAgent{Name: "probe", Description: "帮助", Instruction: "只读", MaxIterations: 2})
	if err != nil {
		t.Fatalf("NewWithSubAgents: %v", err)
	}
	if a.runner == nil || a.streamRunner == nil {
		t.Fatalf("runners not configured: %+v", a)
	}
}

func TestChatAndStreamInputValidation(t *testing.T) {
	ctx := context.Background()
	a, err := New(ctx, &stubModel{reply: ""}, "instruction", 3)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := a.Chat(ctx, "   "); err == nil {
		t.Fatal("Chat accepted blank input")
	}
	if _, err := a.Chat(ctx, "hello"); err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("Chat empty reply error = %v", err)
	}
	if _, err := a.ChatWithHistory(ctx, nil, "hello"); err == nil {
		t.Fatal("ChatWithHistory accepted an empty reply")
	}

	if err := a.Stream(ctx, " ", func(worktool.Event) error { return nil }); err == nil {
		t.Fatal("Stream accepted blank input")
	}
	if err := a.Stream(ctx, "hello", nil); err == nil {
		t.Fatal("Stream accepted a nil callback")
	}
	if err := (&Agent{}).StreamWithHistory(ctx, nil, "hello", func(worktool.Event) error { return nil }); err == nil {
		t.Fatal("Stream accepted a nil stream runner")
	}
	if err := a.StreamWithHistory(ctx, nil, "hello", func(worktool.Event) error { return nil }); err != nil {
		t.Fatalf("StreamWithHistory: %v", err)
	}

	if err := a.ResumeStream(ctx, "cp", "i", worktool.ApprovalDecision{}, nil); err == nil {
		t.Fatal("ResumeStream accepted a nil callback")
	}
	if err := (&Agent{}).ResumeStream(ctx, "cp", "i", worktool.ApprovalDecision{}, func(worktool.Event) error { return nil }); err == nil {
		t.Fatal("ResumeStream accepted a nil runner")
	}
	if err := (&Agent{streamRunner: &adk.Runner{}}).ResumeStream(ctx, " ", " ", worktool.ApprovalDecision{}, func(worktool.Event) error { return nil }); err == nil {
		t.Fatal("ResumeStream accepted blank ids")
	}
}

func TestChatWithHistoryRunsStubModel(t *testing.T) {
	ctx := context.Background()
	a, err := New(ctx, &stubModel{reply: "回答"}, "instruction", 3)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	history := []*schema.Message{schema.UserMessage("上一轮")}
	reply, err := a.ChatWithHistory(ctx, history, "这一轮")
	if err != nil {
		t.Fatalf("ChatWithHistory: %v", err)
	}
	if reply != "回答" {
		t.Fatalf("reply = %q", reply)
	}
	if len(history) != 1 {
		t.Fatalf("history mutated: %+v", history)
	}
}

func TestConsumeEvents(t *testing.T) {
	ctx := context.Background()
	iterator, generator := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	generator.Send(nil)
	generator.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{Message: schema.UserMessage("ignored")}}})
	generator.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{Message: schema.AssistantMessage("第一段", nil)}}})
	generator.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{
		IsStreaming:   true,
		MessageStream: schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("流", nil), schema.AssistantMessage("式", nil)}),
	}}})
	generator.Close()

	reply, err := (&Agent{}).consumeEvents(ctx, iterator)
	if err != nil {
		t.Fatalf("consumeEvents: %v", err)
	}
	if reply != "流式" {
		t.Fatalf("reply = %q, want 流式", reply)
	}

	iterator, generator = adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	generator.Send(&adk.AgentEvent{Err: errors.New("boom")})
	generator.Close()
	if _, err := (&Agent{}).consumeEvents(ctx, iterator); err == nil || !strings.Contains(err.Error(), "agent run: boom") {
		t.Fatalf("error event = %v", err)
	}

	iterator, generator = adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	interrupt := &adk.InterruptInfo{InterruptContexts: []*adk.InterruptCtx{{
		ID:          "i-1",
		IsRootCause: true,
		Info:        approvalInfo{ApprovalID: "a-1", CheckpointID: "cp-1", ToolName: "terminal_exec"},
	}}}
	generator.Send(&adk.AgentEvent{Action: &adk.AgentAction{Interrupted: interrupt}})
	generator.Close()
	if _, err := (&Agent{}).consumeEvents(ctx, iterator); !errors.Is(err, ErrInterrupted) {
		t.Fatalf("interrupt error = %v, want ErrInterrupted", err)
	}
}

func TestConsumeStream(t *testing.T) {
	ctx := context.Background()
	var events []worktool.Event
	ctx = worktool.WithEmitter(ctx, func(event worktool.Event) error {
		events = append(events, event)
		return nil
	})

	iterator, generator := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	generator.Send(nil)
	generator.Send(&adk.AgentEvent{Output: nil})
	generator.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{
		IsStreaming: true,
		MessageStream: schema.StreamReaderFromArray([]*schema.Message{
			schema.AssistantMessage("你", nil),
			schema.AssistantMessage("好", []schema.ToolCall{{ID: "c1", Function: schema.FunctionCall{Name: "project_scan"}}}),
		}),
	}}, AgentName: "repo_analyzer"})
	generator.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{
		Message: schema.AssistantMessage("你好", nil),
	}}, AgentName: "repo_analyzer"})
	generator.Close()
	if err := (&Agent{}).consumeStream(ctx, iterator, func(event worktool.Event) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("consumeStream: %v", err)
	}
	var deltas, observes int
	for _, event := range events {
		switch event.Kind {
		case worktool.EventDelta:
			deltas++
		case worktool.EventObserve:
			observes++
		}
	}
	if deltas != 2 || observes != 1 {
		t.Fatalf("events = %+v, want 2 deltas and 1 observe", events)
	}

	iterator, generator = adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	generator.Send(&adk.AgentEvent{Err: errors.New("boom")})
	generator.Close()
	if err := (&Agent{}).consumeStream(ctx, iterator, func(worktool.Event) error { return nil }); err == nil {
		t.Fatal("consumeStream ignored an error event")
	}

	iterator, generator = adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	generator.Send(&adk.AgentEvent{Action: &adk.AgentAction{Interrupted: &adk.InterruptInfo{
		InterruptContexts: []*adk.InterruptCtx{{ID: "i-1", IsRootCause: true, Info: approvalInfo{ApprovalID: "a-1"}}},
	}}})
	generator.Close()
	if err := (&Agent{}).consumeStream(ctx, iterator, func(worktool.Event) error { return nil }); !errors.Is(err, ErrInterrupted) {
		t.Fatalf("interrupt error = %v, want ErrInterrupted", err)
	}
}

func TestEventReplyAndDrainStream(t *testing.T) {
	if text, err := eventReply(nil); err != nil || text != "" {
		t.Fatalf("eventReply(nil) = %q, %v", text, err)
	}
	if _, err := eventReply(&adk.AgentEvent{Err: errors.New("boom")}); err == nil {
		t.Fatal("eventReply ignored an error")
	}
	if text, err := eventReply(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{Message: schema.UserMessage("x")}}}); err != nil || text != "" {
		t.Fatalf("eventReply(user) = %q, %v", text, err)
	}
	if text, err := eventReply(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{IsStreaming: true}}}); err != nil || text != "" {
		t.Fatalf("eventReply(nil stream) = %q, %v", text, err)
	}
	text, err := eventReply(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.TypedMessageVariant[*schema.Message]{
		IsStreaming:   true,
		MessageStream: schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("a", nil), schema.AssistantMessage("b", nil)}),
	}}})
	if err != nil || text != "ab" {
		t.Fatalf("eventReply(stream) = %q, %v", text, err)
	}

	stream := schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("x", nil), nil, schema.AssistantMessage("y", nil)})
	if text, err := drainStream(stream); err != nil || text != "xy" {
		t.Fatalf("drainStream = %q, %v", text, err)
	}

	reader, writer := schema.Pipe[*schema.Message](1)
	writer.Send(nil, errors.New("boom"))
	writer.Close()
	if _, err := drainStream(reader); err == nil || !strings.Contains(err.Error(), "read model stream") {
		t.Fatalf("drainStream error = %v", err)
	}
}

func TestStreamDeltas(t *testing.T) {
	ctx := context.Background()
	var chunks, deltas []string
	stream := schema.StreamReaderFromArray([]*schema.Message{
		schema.AssistantMessage("a", nil),
		nil,
		schema.AssistantMessage("b", nil),
	})
	err := streamDeltas(ctx, stream,
		func(chunk *schema.Message) error { chunks = append(chunks, chunk.Content); return nil },
		func(text string) error { deltas = append(deltas, text); return nil })
	if err != nil {
		t.Fatalf("streamDeltas: %v", err)
	}
	if len(chunks) != 2 || len(deltas) != 2 {
		t.Fatalf("chunks = %v, deltas = %v", chunks, deltas)
	}

	stream = schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("a", nil)})
	if err := streamDeltas(ctx, stream, nil, func(string) error { return errors.New("delta") }); err == nil {
		t.Fatal("streamDeltas ignored a delta error")
	}

	stream = schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("a", nil)})
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := streamDeltas(cancelCtx, stream, nil, func(string) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v, want context.Canceled", err)
	}

	reader, writer := schema.Pipe[*schema.Message](1)
	writer.Send(nil, errors.New("boom"))
	writer.Close()
	if err := streamDeltas(ctx, reader, nil, func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "read model stream") {
		t.Fatalf("stream error = %v", err)
	}
}

func TestObserveSubAgentCalls(t *testing.T) {
	var events []worktool.Event
	emit := func(event worktool.Event) error {
		events = append(events, event)
		return nil
	}
	seen := map[string]bool{}
	calls := []schema.ToolCall{
		{ID: "c1", Function: schema.FunctionCall{Name: "project_scan"}},
		{ID: "c1", Function: schema.FunctionCall{Name: "project_scan"}},
		{ID: "c2", Function: schema.FunctionCall{Name: "read_files"}},
		{ID: "c3", Function: schema.FunctionCall{Name: " "}},
	}
	if err := observeSubAgentCalls(mainAgentName, calls, seen, emit); err != nil {
		t.Fatalf("main agent: %v", err)
	}
	if err := observeSubAgentCalls("", calls, seen, emit); err != nil {
		t.Fatalf("empty agent: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
	}
	if err := observeSubAgentCalls("repo_analyzer", calls, seen, emit); err != nil {
		t.Fatalf("observe: %v", err)
	}
	if len(events) != 2 || events[0].Content != "调用工具 project_scan" || events[0].AgentName != "repo_analyzer" {
		t.Fatalf("events = %+v", events)
	}
	if err := observeSubAgentCalls("repo_analyzer", calls, seen, emit); err != nil {
		t.Fatalf("observe dedup: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("dedup emitted again: %+v", events)
	}
	if err := observeSubAgentCalls("repo_analyzer", calls, map[string]bool{}, func(worktool.Event) error {
		return errors.New("sink")
	}); err == nil {
		t.Fatal("observeSubAgentCalls ignored a sink failure")
	}
}

func TestHandleInterrupt(t *testing.T) {
	ctx := worktool.WithEmitter(context.Background(), func(worktool.Event) error { return nil })
	a := &Agent{}
	if err := a.handleInterrupt(ctx, nil); err == nil {
		t.Fatal("handleInterrupt accepted nil info")
	}
	if err := a.handleInterrupt(ctx, &adk.InterruptInfo{}); err == nil {
		t.Fatal("handleInterrupt accepted no root cause")
	}
	twoRoots := &adk.InterruptInfo{InterruptContexts: []*adk.InterruptCtx{{ID: "a", IsRootCause: true}, {ID: "b", IsRootCause: true}}}
	if err := a.handleInterrupt(ctx, twoRoots); err == nil {
		t.Fatal("handleInterrupt accepted two root causes")
	}
	badInfo := &adk.InterruptInfo{InterruptContexts: []*adk.InterruptCtx{{ID: "a", IsRootCause: true, Info: "bad"}}}
	if err := a.handleInterrupt(ctx, badInfo); err == nil {
		t.Fatal("handleInterrupt accepted invalid info")
	}

	approvals := &stubApprovals{}
	a.approvals = approvals
	info := &adk.InterruptInfo{InterruptContexts: []*adk.InterruptCtx{{
		ID:          "i-1",
		IsRootCause: true,
		Info:        approvalInfo{ApprovalID: "a-1", CheckpointID: "cp-1", ToolName: "terminal_exec", Arguments: "{}", Reason: "需要审批"},
	}}}
	var events []worktool.Event
	ctx = worktool.WithEmitter(context.Background(), func(event worktool.Event) error {
		events = append(events, event)
		return nil
	})
	if err := a.handleInterrupt(ctx, info); err != nil {
		t.Fatalf("handleInterrupt: %v", err)
	}
	if approvals.interruptID != "i-1" {
		t.Fatalf("interrupt id = %q", approvals.interruptID)
	}
	if len(events) != 1 || events[0].Kind != worktool.EventInterrupt || events[0].ApprovalID != "a-1" || events[0].Name != "terminal_exec" {
		t.Fatalf("events = %+v", events)
	}

	approvals.setErr = errors.New("boom")
	if err := a.handleInterrupt(ctx, info); err == nil || !strings.Contains(err.Error(), "record approval interrupt") {
		t.Fatalf("store error = %v", err)
	}
}

func TestRunOptionsAndWithUserMessage(t *testing.T) {
	ctx := context.Background()
	if opts := runOptions(ctx); opts != nil {
		t.Fatalf("runOptions without metadata = %+v", opts)
	}
	ctx = worktool.WithRunMetadata(ctx, worktool.RunMetadata{SessionID: "s", CheckpointID: " "})
	if opts := runOptions(ctx); opts != nil {
		t.Fatalf("runOptions with blank checkpoint = %+v", opts)
	}
	ctx = worktool.WithRunMetadata(ctx, worktool.RunMetadata{SessionID: "s", CheckpointID: "cp"})
	if opts := runOptions(ctx); len(opts) != 1 {
		t.Fatalf("runOptions with checkpoint = %+v", opts)
	}

	history := []*schema.Message{schema.UserMessage("旧")}
	messages := withUserMessage(history, "新")
	if len(messages) != 2 || messages[1].Content != "新" || messages[1].Role != schema.User {
		t.Fatalf("withUserMessage = %+v", messages)
	}
	if len(history) != 1 {
		t.Fatalf("history mutated: %+v", history)
	}
}

func TestApprovalInfoAndResultHelpers(t *testing.T) {
	info := approvalInfo{ApprovalID: "a"}
	if got, ok := approvalInfoOf(info); !ok || got.ApprovalID != "a" {
		t.Fatalf("approvalInfoOf value = %+v, %v", got, ok)
	}
	if got, ok := approvalInfoOf(&info); !ok || got.ApprovalID != "a" {
		t.Fatalf("approvalInfoOf pointer = %+v, %v", got, ok)
	}
	var nilInfo *approvalInfo
	if _, ok := approvalInfoOf(nilInfo); ok {
		t.Fatal("approvalInfoOf accepted a nil pointer")
	}
	if _, ok := approvalInfoOf("x"); ok {
		t.Fatal("approvalInfoOf accepted a string")
	}

	var payload struct {
		Error   string `json:"error"`
		Comment string `json:"comment"`
		Code    int    `json:"code"`
	}
	if err := json.Unmarshal([]byte(approvalResult(403, "拒绝", "备注")), &payload); err != nil {
		t.Fatalf("unmarshal approvalResult: %v", err)
	}
	if payload.Error != "拒绝" || payload.Comment != "备注" || payload.Code != 403 {
		t.Fatalf("approvalResult = %+v", payload)
	}
}

func TestFinishApproval(t *testing.T) {
	ctx := context.Background()
	approvals := &stubApprovals{}
	state := approvalState{ApprovalID: "a-1"}
	if err := finishApproval(ctx, approvals, state, nil); err != nil {
		t.Fatalf("finishApproval: %v", err)
	}
	if approvals.finished != store.ApprovalExecuted {
		t.Fatalf("status = %q, want executed", approvals.finished)
	}

	approvals = &stubApprovals{}
	if err := finishApproval(ctx, approvals, state, &compose.ToolOutput{Result: `{"code":1}`}); err != nil {
		t.Fatalf("finishApproval failed result: %v", err)
	}
	if approvals.finished != store.ApprovalFailed {
		t.Fatalf("status = %q, want failed", approvals.finished)
	}

	approvals = &stubApprovals{finishErr: errors.New("boom")}
	if err := finishApproval(ctx, approvals, state, nil); err == nil || !strings.Contains(err.Error(), "finish approval") {
		t.Fatalf("finish error = %v", err)
	}
}

func TestApprovalMiddlewarePassthrough(t *testing.T) {
	ctx := context.Background()
	next := func(context.Context, *compose.ToolInput) (*compose.ToolOutput, error) {
		return &compose.ToolOutput{Result: "next"}, nil
	}
	if out, err := ApprovalMiddleware(nil).Invokable(next)(ctx, &compose.ToolInput{Name: "terminal_exec"}); err != nil || out.Result != "next" {
		t.Fatalf("nil approvals = %+v, %v", out, err)
	}
	middleware := ApprovalMiddleware(&stubApprovals{}).Invokable(next)
	if out, err := middleware(ctx, &compose.ToolInput{Name: "read_files"}); err != nil || out.Result != "next" {
		t.Fatalf("non-terminal tool = %+v, %v", out, err)
	}
	if out, err := middleware(ctx, &compose.ToolInput{Name: "terminal_exec", Arguments: "not json"}); err != nil || out.Result != "next" {
		t.Fatalf("invalid arguments = %+v, %v", out, err)
	}
	if out, err := middleware(ctx, &compose.ToolInput{Name: "terminal_exec", Arguments: `{"command":"go test ./..."}`}); err != nil || out.Result != "next" {
		t.Fatalf("safe command = %+v, %v", out, err)
	}
	if out, err := middleware(ctx, &compose.ToolInput{Name: "terminal_exec", Arguments: `{"command":"rm -rf x"}`}); err != nil || out.Result != "next" {
		t.Fatalf("dangerous command without metadata = %+v, %v", out, err)
	}

	approvals := &stubApprovals{pendingErr: errors.New("boom")}
	runCtx := worktool.WithRunMetadata(ctx, worktool.RunMetadata{SessionID: "s", CheckpointID: "cp"})
	if _, err := ApprovalMiddleware(approvals).Invokable(next)(runCtx, &compose.ToolInput{Name: "terminal_exec", Arguments: `{"command":"rm -rf x"}`}); err == nil || !strings.Contains(err.Error(), "check pending approval") {
		t.Fatalf("pending store error = %v", err)
	}
}
