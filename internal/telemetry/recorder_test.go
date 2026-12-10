package telemetry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
)

const requestID = "11111111-2222-3333-4444-555555555555"

var (
	modelInfo = &callbacks.RunInfo{Name: "ChatModel", Component: components.ComponentOfChatModel}
	agentInfo = &callbacks.RunInfo{Name: "compose", Component: adk.ComponentOfAgent}
	toolInfo  = &callbacks.RunInfo{Name: "project_scan", Component: components.ComponentOfTool}
)

type captureStore struct {
	calls []store.ModelCall
	spans []store.Span
	err   error
}

func (s *captureStore) SaveTelemetry(_ context.Context, calls []store.ModelCall, spans []store.Span) error {
	if s.err != nil {
		return s.err
	}
	s.calls = append(s.calls, calls...)
	s.spans = append(s.spans, spans...)
	return nil
}

func newTestRecorder(t *testing.T, prices bool) (*Recorder, *captureStore) {
	t.Helper()
	store := &captureStore{}
	cfg := Config{ServiceName: "test-agent", ModelName: "test-model"}
	if prices {
		table, err := NewPriceTable("CNY", "v1", []PriceEntry{{
			Name: "test-model", InputCacheHit: 0.025, InputCacheMiss: 0.15, Output: 0.6,
		}})
		if err != nil {
			t.Fatalf("NewPriceTable: %v", err)
		}
		cfg.Prices = table
	}
	recorder, err := New(context.Background(), cfg, store, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })
	return recorder, store
}

func testUsage() *schema.TokenUsage {
	return &schema.TokenUsage{
		PromptTokens:       1000,
		PromptTokenDetails: schema.PromptTokenDetails{CachedTokens: 400},
		CompletionTokens:   100,
		TotalTokens:        1100,
	}
}

func messageWithUsage(content string) *schema.Message {
	message := schema.AssistantMessage(content, nil)
	message.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: testUsage()}
	return message
}

func handler(ctx context.Context, t *testing.T) callbacks.Handler {
	t.Helper()
	handlers := CallbacksFrom(ctx)
	if len(handlers) != 1 {
		t.Fatalf("CallbacksFrom returned %d handlers, want 1", len(handlers))
	}
	return handlers[0]
}

func TestParseTraceID(t *testing.T) {
	id, ok := parseTraceID(requestID)
	if !ok {
		t.Fatal("parseTraceID rejected a UUID")
	}
	if got := id.String(); got != "11111111222233334444555555555555" {
		t.Fatalf("trace id = %q", got)
	}
	for _, invalid := range []string{"", "not-a-uuid", "1111"} {
		if _, ok := parseTraceID(invalid); ok {
			t.Fatalf("parseTraceID accepted %q", invalid)
		}
	}
}

func TestTraceIDForNonUUIDIsStable(t *testing.T) {
	first := traceIDFor("req-123")
	second := traceIDFor("req-123")
	other := traceIDFor("req-124")
	if !first.IsValid() || first != second {
		t.Fatalf("trace ids = %v, %v; want stable valid id", first, second)
	}
	if first == other {
		t.Fatal("different request ids produced the same trace id")
	}
}

func TestTurnUsesRequestIDAndRecordsModelCall(t *testing.T) {
	recorder, captured := newTestRecorder(t, true)
	ctx := WithTraceID(context.Background(), requestID)
	ctx, turn := recorder.StartTurn(ctx, TurnAttrs{SessionID: "session-1", UserID: "user-1", TurnID: "turn-1"})
	if turn == nil {
		t.Fatal("StartTurn returned no turn")
	}

	h := handler(ctx, t)
	agentCtx := h.OnStart(ctx, agentInfo, &adk.AgentCallbackInput{})
	modelCtx := h.OnStart(agentCtx, modelInfo, []*schema.Message{schema.UserMessage("hello")})
	h.OnEnd(modelCtx, modelInfo, messageWithUsage("hi there"))
	h.OnEnd(agentCtx, agentInfo, &adk.AgentCallbackOutput{})

	summary, err := recorder.FlushTurn(ctx, "message-1", nil)
	if err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	if len(captured.calls) != 1 {
		t.Fatalf("model calls = %d, want 1", len(captured.calls))
	}
	call := captured.calls[0]
	if call.TraceID != "11111111222233334444555555555555" {
		t.Fatalf("call trace id = %q", call.TraceID)
	}
	if call.Agent != "compose" || call.Model != "test-model" || call.Status != "ok" {
		t.Fatalf("call = %+v", call)
	}
	if call.UserID != "user-1" {
		t.Fatalf("call user id = %q, want user-1", call.UserID)
	}
	if call.PromptTokens != 1000 || call.CachedTokens != 400 || call.CompletionTokens != 100 || call.TotalTokens != 1100 {
		t.Fatalf("call tokens = %+v", call)
	}
	if call.CostMicros == nil || *call.CostMicros != 160 {
		t.Fatalf("call cost = %v, want 160", call.CostMicros)
	}
	if call.MessageID == nil || *call.MessageID != "message-1" {
		t.Fatalf("call message id = %v", call.MessageID)
	}
	if summary.CostMicros != 160 || !summary.Priced || summary.Unpriced || summary.ModelCalls != 1 {
		t.Fatalf("summary = %+v", summary)
	}

	var turnSpan, agentSpan, modelSpan *store.Span
	for i := range captured.spans {
		switch captured.spans[i].Name {
		case "turn":
			turnSpan = &captured.spans[i]
		case "agent.compose":
			agentSpan = &captured.spans[i]
		case "model.call":
			modelSpan = &captured.spans[i]
		}
	}
	if turnSpan == nil || agentSpan == nil || modelSpan == nil {
		t.Fatalf("spans = %+v", captured.spans)
	}
	if turnSpan.ParentSpanID != nil {
		t.Fatalf("turn parent = %v, want nil", *turnSpan.ParentSpanID)
	}
	if agentSpan.ParentSpanID == nil || *agentSpan.ParentSpanID != turnSpan.ID {
		t.Fatalf("agent parent = %v, want %s", agentSpan.ParentSpanID, turnSpan.ID)
	}
	if modelSpan.ParentSpanID == nil || *modelSpan.ParentSpanID != agentSpan.ID {
		t.Fatalf("model parent = %v, want %s", modelSpan.ParentSpanID, agentSpan.ID)
	}
	if modelSpan.Agent != "compose" || modelSpan.TraceID != turnSpan.TraceID {
		t.Fatalf("model span = %+v", modelSpan)
	}
}

func TestNestedAgentModelAndToolSpans(t *testing.T) {
	recorder, captured := newTestRecorder(t, false)
	ctx := WithTraceID(context.Background(), requestID)
	ctx, _ = recorder.StartTurn(ctx, TurnAttrs{SessionID: "session-1", TurnID: "turn-1"})
	h := handler(ctx, t)

	agentCtx := h.OnStart(ctx, agentInfo, &adk.AgentCallbackInput{})
	modelCtx := h.OnStart(agentCtx, modelInfo, []*schema.Message{schema.UserMessage("q")})
	h.OnEnd(modelCtx, modelInfo, messageWithUsage("a"))
	toolCtx := h.OnStart(agentCtx, toolInfo, &tool.CallbackInput{ArgumentsInJSON: "{}"})
	h.OnEnd(toolCtx, toolInfo, "scan result")
	h.OnEnd(agentCtx, agentInfo, &adk.AgentCallbackOutput{})

	if _, err := recorder.FlushTurn(ctx, "", nil); err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}

	byName := make(map[string]store.Span, len(captured.spans))
	for _, span := range captured.spans {
		byName[span.Name] = span
	}
	agentSpan, ok := byName["agent.compose"]
	if !ok {
		t.Fatalf("agent span missing: %+v", captured.spans)
	}
	modelSpan := byName["model.call"]
	toolSpan := byName["tool.project_scan"]
	if modelSpan.ParentSpanID == nil || *modelSpan.ParentSpanID != agentSpan.ID {
		t.Fatalf("model parent = %v, want agent %s", modelSpan.ParentSpanID, agentSpan.ID)
	}
	if toolSpan.ParentSpanID == nil || *toolSpan.ParentSpanID != agentSpan.ID {
		t.Fatalf("tool parent = %v, want agent %s", toolSpan.ParentSpanID, agentSpan.ID)
	}
	if toolSpan.Tool != "project_scan" || toolSpan.Agent != "compose" {
		t.Fatalf("tool span attribution = %+v", toolSpan)
	}
}

func TestStreamingModelCallReadsUsageFromLastChunk(t *testing.T) {
	recorder, captured := newTestRecorder(t, true)
	ctx, _ := recorder.StartTurn(WithTraceID(context.Background(), requestID), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)

	modelCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	reader, writer := schema.Pipe[callbacks.CallbackOutput](2)
	go func() {
		defer writer.Close()
		writer.Send(schema.AssistantMessage("hi", nil), nil)
		writer.Send(messageWithUsage(""), nil)
	}()
	h.OnEndWithStreamOutput(modelCtx, modelInfo, reader)

	if _, err := recorder.FlushTurn(ctx, "", nil); err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	if len(captured.calls) != 1 {
		t.Fatalf("model calls = %d, want 1", len(captured.calls))
	}
	if captured.calls[0].TotalTokens != 1100 || captured.calls[0].CostMicros == nil {
		t.Fatalf("streaming call = %+v", captured.calls[0])
	}
}

func TestUnpricedAndErrorCalls(t *testing.T) {
	recorder, captured := newTestRecorder(t, false)
	ctx, _ := recorder.StartTurn(WithTraceID(context.Background(), requestID), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)

	okCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	h.OnEnd(okCtx, modelInfo, messageWithUsage("ok"))

	errCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("again")})
	h.OnError(errCtx, modelInfo, errors.New("model down"))

	summary, err := recorder.FlushTurn(ctx, "", nil)
	if err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	if summary.Priced || !summary.Unpriced {
		t.Fatalf("summary pricing = %+v", summary)
	}
	if len(captured.calls) != 2 {
		t.Fatalf("model calls = %d, want 2", len(captured.calls))
	}
	if captured.calls[0].CostMicros != nil {
		t.Fatalf("unpriced call cost = %v, want nil", *captured.calls[0].CostMicros)
	}
	if captured.calls[1].Status != "error" || captured.calls[1].PromptTokens != 0 || captured.calls[1].ErrorMessage == "" {
		t.Fatalf("error call = %+v", captured.calls[1])
	}
}

func TestFlushTurnPersistsAfterCancellation(t *testing.T) {
	recorder, captured := newTestRecorder(t, true)
	base := WithTraceID(context.Background(), requestID)
	ctx, _ := recorder.StartTurn(base, TurnAttrs{SessionID: "s", TurnID: "t"})
	runCtx, cancel := context.WithCancel(ctx)
	h := handler(ctx, t)
	modelCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	h.OnEnd(modelCtx, modelInfo, messageWithUsage("ok"))
	cancel()

	summary, err := recorder.FlushTurn(runCtx, "", runCtx.Err())
	if err != nil {
		t.Fatalf("FlushTurn after cancel: %v", err)
	}
	if len(captured.calls) != 1 {
		t.Fatalf("cancelled turn lost its call: %+v", captured.calls)
	}
	var turnStatus string
	for _, span := range captured.spans {
		if span.Name == "turn" {
			turnStatus = span.Status
		}
	}
	if turnStatus != "cancelled" {
		t.Fatalf("turn span status = %q, want cancelled", turnStatus)
	}
	if summary.CostMicros != 160 {
		t.Fatalf("summary cost = %d, want 160", summary.CostMicros)
	}
}

func TestStreamingCallbackDoesNotBlockOnUnfinishedStream(t *testing.T) {
	recorder, captured := newTestRecorder(t, false)
	ctx, _ := recorder.StartTurn(context.Background(), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)

	modelCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	reader, writer := schema.Pipe[callbacks.CallbackOutput](1)
	if writer.Send(schema.AssistantMessage("partial", nil), nil) {
		t.Fatal("pipe send aborted")
	}

	returned := make(chan struct{})
	go func() {
		h.OnEndWithStreamOutput(modelCtx, modelInfo, reader)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("onEndWithStreamOutput blocked until the stream ended")
	}

	// Finishing the stream lets the async reader complete before the flush.
	writer.Close()
	if _, err := recorder.FlushTurn(ctx, "", nil); err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	if len(captured.calls) != 1 || captured.calls[0].TotalTokens != 0 {
		t.Fatalf("streaming call = %+v", captured.calls)
	}
}

func TestAgentSpanSpansTheWholeRun(t *testing.T) {
	recorder, captured := newTestRecorder(t, false)
	ctx, _ := recorder.StartTurn(context.Background(), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)

	agentCtx := h.OnStart(ctx, agentInfo, &adk.AgentCallbackInput{})
	events, generator := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	h.OnEnd(agentCtx, agentInfo, &adk.AgentCallbackOutput{Events: events})
	time.Sleep(30 * time.Millisecond)
	generator.Send(&adk.AgentEvent{})
	generator.Close()

	if _, err := recorder.FlushTurn(ctx, "", nil); err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	var agentStoreSpan *store.Span
	for i := range captured.spans {
		if captured.spans[i].Name == "agent.compose" {
			agentStoreSpan = &captured.spans[i]
		}
	}
	if agentStoreSpan == nil {
		t.Fatalf("agent span missing: %+v", captured.spans)
	}
	if agentStoreSpan.DurationMS < 20 {
		t.Fatalf("agent duration = %dms, want the full run", agentStoreSpan.DurationMS)
	}
}

func TestAgentSpanIsCancelledWhenRunContextEnds(t *testing.T) {
	recorder, captured := newTestRecorder(t, false)
	ctx, _ := recorder.StartTurn(context.Background(), TurnAttrs{SessionID: "s", TurnID: "t"})
	runCtx, cancel := context.WithCancel(ctx)
	h := handler(runCtx, t)

	agentCtx := h.OnStart(runCtx, agentInfo, &adk.AgentCallbackInput{})
	events, generator := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	h.OnEnd(agentCtx, agentInfo, &adk.AgentCallbackOutput{Events: events})
	cancel()
	generator.Close()

	if _, err := recorder.FlushTurn(runCtx, "", runCtx.Err()); err != nil {
		t.Fatalf("FlushTurn: %v", err)
	}
	statuses := make(map[string]string, len(captured.spans))
	for _, span := range captured.spans {
		statuses[span.Name] = span.Status
	}
	if statuses["agent.compose"] != "cancelled" {
		t.Fatalf("agent status = %q, want cancelled (spans: %+v)", statuses["agent.compose"], statuses)
	}
	if statuses["turn"] != "cancelled" {
		t.Fatalf("turn status = %q, want cancelled", statuses["turn"])
	}
}

// failingStore rejects every write, simulating an unwritable telemetry sink.
type failingStore struct{ err error }

func (s *failingStore) SaveTelemetry(context.Context, []store.ModelCall, []store.Span) error {
	return s.err
}

func TestFlushTurnReportsSaveFailureButKeepsSummary(t *testing.T) {
	captured := &failingStore{err: errors.New("disk full")}
	recorder, err := New(context.Background(), Config{ServiceName: "test-agent", ModelName: "test-model"}, captured, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })

	ctx, _ := recorder.StartTurn(WithTraceID(context.Background(), requestID), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)
	modelCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	h.OnEnd(modelCtx, modelInfo, messageWithUsage("ok"))

	summary, err := recorder.FlushTurn(ctx, "", nil)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("FlushTurn error = %v, want the save failure", err)
	}
	if summary.ModelCalls != 1 || summary.Usage.Total != 1100 {
		t.Fatalf("summary = %+v, want the usage even when the write failed", summary)
	}
}

func TestUnreachableOTLPEndpointStillRecordsLocally(t *testing.T) {
	captured := &captureStore{}
	recorder, err := New(context.Background(), Config{
		ServiceName:       "test-agent",
		ModelName:         "test-model",
		OTLPTraceEndpoint: "http://127.0.0.1:1/v1/traces",
	}, captured, nil)
	if err != nil {
		t.Fatalf("New with an unreachable collector: %v", err)
	}
	// The batch exporter waits on the dead collector at shutdown; bound it so the
	// test does not pay the full exporter timeout.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_ = recorder.Close(ctx)
	})

	ctx, _ := recorder.StartTurn(WithTraceID(context.Background(), requestID), TurnAttrs{SessionID: "s", TurnID: "t"})
	h := handler(ctx, t)
	modelCtx := h.OnStart(ctx, modelInfo, []*schema.Message{schema.UserMessage("hi")})
	h.OnEnd(modelCtx, modelInfo, messageWithUsage("ok"))

	if _, err := recorder.FlushTurn(ctx, "", nil); err != nil {
		t.Fatalf("FlushTurn with an unreachable collector: %v", err)
	}
	if len(captured.calls) != 1 || len(captured.spans) == 0 {
		t.Fatalf("local persistence = %d calls, %d spans", len(captured.calls), len(captured.spans))
	}
}
