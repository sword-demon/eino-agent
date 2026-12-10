package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"eino-agent/internal/agent"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
	workspacetool "eino-agent/internal/tool"
)

func schemaUsage() *schema.TokenUsage {
	return &schema.TokenUsage{
		PromptTokens:       1000,
		PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 400},
		CompletionTokens:   100,
		TotalTokens:        1100,
	}
}

type telemetryRouterSpec struct {
	root      string
	tools     []einoTool.BaseTool
	subAgents []agent.SubAgent
	approval  bool
	// noPrices leaves the price table empty so every call is unpriced.
	noPrices bool
	// failingFlush makes the recorder's writes fail while the query endpoints
	// still see the real store.
	failingFlush bool
	// logSink, when set, collects the server-side log so a test can prove a
	// swallowed failure was still reported there.
	logSink io.Writer
}

// brokenTelemetryStore rejects every write, simulating an unwritable sink.
type brokenTelemetryStore struct{ err error }

func (s brokenTelemetryStore) SaveTelemetry(context.Context, []store.ModelCall, []store.Span) error {
	return s.err
}

// logBuffer collects server logs so a test can assert that a failure swallowed
// on the wire was still reported to the operator.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func specLogger(spec telemetryRouterSpec) *slog.Logger {
	if spec.logSink == nil {
		return testLogger()
	}
	return slog.New(slog.NewTextHandler(spec.logSink, nil))
}

func newTelemetryRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], spec telemetryRouterSpec) (http.Handler, *store.Store) {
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

	options := agent.Options{}
	if spec.approval {
		options = agent.Options{CheckPointStore: st.Checkpoints(), ApprovalStore: st}
	}
	assistant, err := agent.NewWithSubAgentsAndOptions(context.Background(), chatModel,
		"You are a test assistant.", 4, spec.tools, options, spec.subAgents...)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, specLogger(spec))
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}

	entries := []telemetry.PriceEntry{{
		Name: "test-model", InputCacheHit: 0.025, InputCacheMiss: 0.15, Output: 0.6,
	}}
	if spec.noPrices {
		entries = nil
	}
	prices, err := telemetry.NewPriceTable("CNY", "v1", entries)
	if err != nil {
		t.Fatalf("build price table: %v", err)
	}
	var recorderStore telemetry.Store = st
	if spec.failingFlush {
		recorderStore = brokenTelemetryStore{err: errors.New("telemetry sink is down")}
	}
	recorder, err := telemetry.New(context.Background(), telemetry.Config{
		ServiceName: "test-agent",
		ModelName:   "test-model",
		Prices:      prices,
	}, recorderStore, specLogger(spec))
	if err != nil {
		t.Fatalf("build telemetry: %v", err)
	}
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })

	h, _ := httpx.NewRouter(httpx.Deps{
		Chat:          service,
		Sessions:      service,
		WorkspaceRoot: spec.root,
		Logger:        specLogger(spec),
		MaxBodyBytes:  1 << 20,
		Recorder:      recorder,
		Telemetry:     st,
		Build:         dto.BuildInfo{Version: "test-version", Commit: "test-commit", BuiltAt: "2026-12-07T00:00:00Z"},
	})
	return h, st
}

func postStreamAs(t *testing.T, handler http.Handler, body, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func postChatAs(t *testing.T, handler http.Handler, body, requestID, idempotencyKey string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func postResumeAs(t *testing.T, handler http.Handler, sessionID, approvalID, decision, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"session_id":  sessionID,
		"approval_id": approvalID,
		"decision":    decision,
	})
	if err != nil {
		t.Fatalf("marshal resume: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/chat/resume", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func traceHex(requestID string) string {
	return strings.ReplaceAll(requestID, "-", "")
}

func spansByName(spans []store.Span) map[string]store.Span {
	result := make(map[string]store.Span, len(spans))
	for _, span := range spans {
		result[span.Name] = span
	}
	return result
}

func requireChild(t *testing.T, spans map[string]store.Span, child, parent string) store.Span {
	t.Helper()
	span, ok := spans[child]
	if !ok {
		t.Fatalf("span %q missing from %v", child, spanNames(spans))
	}
	target, ok := spans[parent]
	if !ok {
		t.Fatalf("span %q missing from %v", parent, spanNames(spans))
	}
	if span.ParentSpanID == nil || *span.ParentSpanID != target.ID {
		t.Fatalf("%s parent = %v, want %s (%s)", child, span.ParentSpanID, target.ID, parent)
	}
	return span
}

func spanNames(spans map[string]store.Span) []string {
	names := make([]string, 0, len(spans))
	for name := range spans {
		names = append(names, name)
	}
	return names
}

func TestTelemetryRecordsStreamedTurnAsTrace(t *testing.T) {
	const requestID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	fake := &fakeModel{reply: "streamed reply", usage: schemaUsage()}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"hello"}`, requestID).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	done := doneEvent(t, events)

	calls, err := st.ListModelCallsBySession(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ListModelCallsBySession: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("model calls = %d, want 1: %+v", len(calls), calls)
	}
	call := calls[0]
	if call.Agent != "compose" || call.Model != "test-model" || call.Status != "ok" {
		t.Fatalf("call = %+v", call)
	}
	if call.TraceID != traceHex(requestID) {
		t.Fatalf("call trace id = %q, want %q", call.TraceID, traceHex(requestID))
	}
	if call.TotalTokens != 1100 || call.CostMicros == nil || *call.CostMicros != 160 {
		t.Fatalf("call usage/cost = %+v", call)
	}
	if call.MessageID == nil || *call.MessageID != done.MessageID {
		t.Fatalf("call message id = %v, want %q", call.MessageID, done.MessageID)
	}

	spans, err := st.ListSpansByTrace(context.Background(), traceHex(requestID))
	if err != nil {
		t.Fatalf("ListSpansByTrace: %v", err)
	}
	byName := spansByName(spans)
	root := byName["HTTP POST /api/chat/stream"]
	if root.ID == "" || root.ParentSpanID != nil || root.Kind != "server" {
		t.Fatalf("http span = %+v", root)
	}
	if root.Status != "ok" || !strings.Contains(root.Attributes, `"http.response.status_code":200`) {
		t.Fatalf("http span status = %+v, attributes = %s", root, root.Attributes)
	}
	turn := byName["turn"]
	if turn.ID == "" || turn.ParentSpanID == nil || *turn.ParentSpanID != root.ID ||
		turn.TurnID != call.TurnID || turn.SessionID != sessionID {
		t.Fatalf("turn span = %+v", turn)
	}
	requireChild(t, byName, "agent.compose", "turn")
	modelSpan := requireChild(t, byName, "model.call", "agent.compose")
	if modelSpan.Agent != "compose" || modelSpan.TraceID != traceHex(requestID) {
		t.Fatalf("model span = %+v", modelSpan)
	}
	if strings.Contains(modelSpan.Attributes, "hello") {
		t.Fatalf("span attributes leaked prompt content: %s", modelSpan.Attributes)
	}
}

func TestTelemetryRecordsNonStreamingTurn(t *testing.T) {
	const requestID = "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	fake := &fakeModel{reply: "plain reply", usage: schemaUsage()}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hello"}`, requestID, ""))
	if envelope.Code != 0 {
		t.Fatalf("chat code = %d: %s", envelope.Code, envelope.Message)
	}
	calls, err := st.ListModelCallsBySession(context.Background(), envelope.Data.SessionID)
	if err != nil || len(calls) != 1 {
		t.Fatalf("model calls = %+v, err = %v", calls, err)
	}
	if calls[0].CostMicros == nil || *calls[0].CostMicros != 160 {
		t.Fatalf("call cost = %v", calls[0].CostMicros)
	}
	spans, err := st.ListSpansByTrace(context.Background(), traceHex(requestID))
	if err != nil || len(spans) != 4 {
		t.Fatalf("spans = %+v, err = %v", spans, err)
	}
	byName := spansByName(spans)
	root, ok := byName["HTTP POST /api/chat"]
	if !ok || root.ParentSpanID != nil {
		t.Fatalf("http span = %+v", root)
	}
	if root.Status != "ok" || !strings.Contains(root.Attributes, `"http.response.status_code":200`) {
		t.Fatalf("http span status = %+v, attributes = %s", root, root.Attributes)
	}
	requireChild(t, byName, "turn", "HTTP POST /api/chat")
}

func TestTelemetryAttributesSubAgentCalls(t *testing.T) {
	const requestID = "cccccccc-dddd-eeee-ffff-000000000000"
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	tools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	fake := &scriptedModel{usage: schemaUsage(), steps: []*schema.Message{
		toolCallMessage("call-agent", "repo_analyzer", `{"request":"分析这个仓库"}`),
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		schema.AssistantMessage(repoReport(), nil),
	}}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{
		root:  root,
		tools: tools,
		subAgents: []agent.SubAgent{
			{
				Name:          "repo_analyzer",
				Description:   "分析工作区仓库并输出结构化报告",
				Instruction:   agent.RepoAnalyzerInstruction,
				MaxIterations: 20,
				Tools:         tools,
			},
			{
				Name:          "project_qa",
				Description:   "基于仓库代码回答追问",
				Instruction:   agent.ProjectQAInstruction,
				MaxIterations: 10,
				Tools:         tools,
			},
		},
	})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"分析这个仓库"}`, requestID).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	doneEvent(t, events)

	calls, err := st.ListModelCallsBySession(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("ListModelCallsBySession: %v", err)
	}
	agents := make(map[string]int)
	for _, call := range calls {
		agents[call.Agent]++
		if call.CostMicros == nil || *call.CostMicros != 160 {
			t.Fatalf("call cost = %+v", call)
		}
	}
	if agents["compose"] != 1 || agents["repo_analyzer"] != 2 {
		t.Fatalf("calls per agent = %+v, want compose=1 repo_analyzer=2", agents)
	}

	spans, err := st.ListSpansByTrace(context.Background(), traceHex(requestID))
	if err != nil {
		t.Fatalf("ListSpansByTrace: %v", err)
	}
	byName := spansByName(spans)
	requireChild(t, byName, "agent.compose", "turn")
	requireChild(t, byName, "tool.repo_analyzer", "agent.compose")
	subAgent := requireChild(t, byName, "agent.repo_analyzer", "tool.repo_analyzer")
	if subAgent.Agent != "repo_analyzer" {
		t.Fatalf("sub-agent span = %+v", subAgent)
	}
	modelCalls := 0
	for _, span := range spans {
		if span.Name == "model.call" {
			modelCalls++
		}
	}
	if modelCalls != len(calls) {
		t.Fatalf("model spans = %d, want %d", modelCalls, len(calls))
	}
}

func TestTelemetryResumeKeepsTurnAndStartsNewTrace(t *testing.T) {
	const firstRequestID = "dddddddd-eeee-ffff-0000-111111111111"
	const secondRequestID = "eeeeeeee-ffff-0000-1111-222222222222"
	root := t.TempDir()
	writeWorkspaceFile(t, root, "marker.txt", "delete me")
	workspaceTools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("workspace tools: %v", err)
	}
	terminalTool, err := workspacetool.NewTerminalTool(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("terminal tool: %v", err)
	}
	fake := &scriptedModel{usage: schemaUsage(), steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`),
		schema.AssistantMessage("已删除 marker.txt。", nil),
	}}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{
		root:     root,
		tools:    append(workspaceTools, terminalTool),
		approval: true,
	})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"删除 marker"}`, firstRequestID).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	interrupt := interruptEvent(t, events)
	if interrupt.CheckpointID == "" {
		t.Fatalf("interrupt = %+v", interrupt)
	}

	firstCalls, err := st.ListModelCallsBySession(context.Background(), sessionID)
	if err != nil || len(firstCalls) != 1 {
		t.Fatalf("first segment calls = %+v, err = %v", firstCalls, err)
	}
	if firstCalls[0].TurnID != interrupt.CheckpointID {
		t.Fatalf("first turn id = %q, want %q", firstCalls[0].TurnID, interrupt.CheckpointID)
	}

	resumed := parseSSE(t, postResumeAs(t, handler, sessionID, interrupt.ApprovalID, "approve", secondRequestID).Body.String())
	done := doneEvent(t, resumed)
	if done.MessageID == "" {
		t.Fatalf("resume did not finish: %+v", resumed)
	}

	allCalls, err := st.ListModelCallsBySession(context.Background(), sessionID)
	if err != nil || len(allCalls) != 2 {
		t.Fatalf("calls after resume = %+v, err = %v", allCalls, err)
	}
	traces := make(map[string]struct{})
	for _, call := range allCalls {
		if call.TurnID != interrupt.CheckpointID {
			t.Fatalf("call turn id = %q, want %q", call.TurnID, interrupt.CheckpointID)
		}
		traces[call.TraceID] = struct{}{}
	}
	if len(traces) != 2 {
		t.Fatalf("trace ids = %v, want 2", traces)
	}
	if _, ok := traces[traceHex(secondRequestID)]; !ok {
		t.Fatalf("resume trace missing: %v", traces)
	}

	for _, traceID := range []string{traceHex(firstRequestID), traceHex(secondRequestID)} {
		spans, err := st.ListSpansByTrace(context.Background(), traceID)
		if err != nil || len(spans) == 0 {
			t.Fatalf("spans for %s = %+v, err = %v", traceID, spans, err)
		}
		byName := spansByName(spans)
		turn, ok := byName["turn"]
		if !ok || turn.TurnID != interrupt.CheckpointID {
			t.Fatalf("turn span for %s = %+v", traceID, turn)
		}
	}
}

func TestTelemetryIdempotentReplayDoesNotDuplicate(t *testing.T) {
	fake := &fakeModel{reply: "idempotent", usage: schemaUsage()}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	first := decodeEnvelope(t, postChatAs(t, handler, `{"content":"same"}`, "ffffffff-0000-1111-2222-333333333333", "key-1"))
	second := decodeEnvelope(t, postChatAs(t, handler, `{"content":"same"}`, "00000000-1111-2222-3333-444444444444", "key-1"))
	if first.Data.MessageID != second.Data.MessageID {
		t.Fatalf("replay message id = %q, want %q", second.Data.MessageID, first.Data.MessageID)
	}
	calls, err := st.ListModelCallsBySession(context.Background(), first.Data.SessionID)
	if err != nil || len(calls) != 1 {
		t.Fatalf("model calls after replay = %+v, err = %v", calls, err)
	}
	spans, err := st.ListSpansByTrace(context.Background(), traceHex("00000000-1111-2222-3333-444444444444"))
	if err != nil {
		t.Fatalf("ListSpansByTrace: %v", err)
	}
	if len(spans) != 0 {
		t.Fatalf("replay created spans: %+v", spans)
	}
}

func TestTelemetryFlushesCancelledStream(t *testing.T) {
	const requestID = "99999999-8888-7777-6666-555555555555"
	gate := make(chan struct{})
	observed := make(chan struct{})
	fake := &fakeModel{reply: "a long streamed reply", streamGate: gate, ctxObserved: observed}
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/chat/stream", strings.NewReader(`{"content":"long"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", requestID)
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}()

	// Cancellation is what closes `observed`, so trigger it on a timer.
	time.AfterFunc(20*time.Millisecond, cancel)
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("run context was not canceled")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return after cancellation")
	}

	calls, err := st.ListModelCallsBySession(context.Background(), "")
	if err == nil {
		t.Fatal("ListModelCallsBySession accepted an empty session")
	}
	// The session id is unknown until the turn is stored; find it by trace.
	spans, err := st.ListSpansByTrace(context.Background(), traceHex(requestID))
	if err != nil {
		t.Fatalf("ListSpansByTrace: %v", err)
	}
	byName := spansByName(spans)
	turn, ok := byName["turn"]
	if !ok {
		t.Fatalf("cancelled turn has no spans: %+v", spans)
	}
	if turn.Status != "cancelled" {
		t.Fatalf("turn status = %q, want cancelled", turn.Status)
	}
	if agent, ok := byName["agent.compose"]; !ok || agent.Status != "cancelled" {
		t.Fatalf("agent span status = %+v, want cancelled", agent)
	}
	if turn.SessionID == "" {
		t.Fatal("turn span missing session id")
	}
	calls, err = st.ListModelCallsBySession(context.Background(), turn.SessionID)
	if err != nil || len(calls) != 1 {
		t.Fatalf("cancelled turn calls = %+v, err = %v", calls, err)
	}
	if calls[0].Status != "ok" {
		t.Fatalf("cancelled model call status = %q", calls[0].Status)
	}
	if calls[0].CostMicros == nil {
		t.Fatal("cancelled model call should still be priced")
	}
}

func TestTelemetryFlushFailureDoesNotChangeChatResult(t *testing.T) {
	fake := &fakeModel{reply: "plain reply", usage: schemaUsage()}
	var logs logBuffer
	handler, st := newTelemetryRouter(t, fake, telemetryRouterSpec{failingFlush: true, logSink: &logs})

	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hello"}`, "12345678-1234-1234-1234-123456789abc", ""))
	if envelope.Code != 0 {
		t.Fatalf("chat code = %d: %s", envelope.Code, envelope.Message)
	}
	if envelope.Data.Content != "plain reply" || envelope.Data.MessageID == "" {
		t.Fatalf("chat data = %+v", envelope.Data)
	}
	if envelope.Data.Usage.TotalTokens != 1100 || envelope.Data.Cost.AmountMicros != 160 {
		t.Fatalf("usage/cost = %+v / %+v", envelope.Data.Usage, envelope.Data.Cost)
	}
	if calls, err := st.ListModelCallsBySession(context.Background(), envelope.Data.SessionID); err != nil || len(calls) != 0 {
		t.Fatalf("failed flush still wrote calls: %+v, err = %v", calls, err)
	}
	if got := logs.String(); !strings.Contains(got, "telemetry sink is down") {
		t.Fatalf("flush failure was not logged: %s", got)
	}
}

func TestTelemetryFlushFailureDoesNotChangeStream(t *testing.T) {
	fake := &fakeModel{reply: "streamed reply", usage: schemaUsage()}
	var logs logBuffer
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{failingFlush: true, logSink: &logs})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"hello"}`, "abcdef01-2345-6789-abcd-ef0123456789").Body.String())
	done := doneEvent(t, events)
	if done.MessageID == "" {
		t.Fatalf("done event = %+v", done)
	}
	if done.Usage == nil || done.Usage.TotalTokens != 1100 {
		t.Fatalf("done usage = %+v", done.Usage)
	}
	if done.Cost == nil || done.Cost.AmountMicros != 160 {
		t.Fatalf("done cost = %+v", done.Cost)
	}
	for _, event := range events {
		if event.Type == "error" {
			t.Fatalf("stream reported an error event: %+v", event)
		}
	}
	if got := logs.String(); !strings.Contains(got, "telemetry sink is down") {
		t.Fatalf("flush failure was not logged: %s", got)
	}
}
