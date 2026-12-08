package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/dto"
	workspacetool "eino-agent/internal/tool"
)

// apiEnvelope decodes the standard {code,message,data,trace_id} shape.
type apiEnvelope[T any] struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    T      `json:"data"`
	TraceID string `json:"trace_id"`
}

func getAPI[T any](t *testing.T, handler http.Handler, path string) apiEnvelope[T] {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s http status = %d, want 200", path, rec.Code)
	}
	var envelope apiEnvelope[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s response %q: %v", path, rec.Body.String(), err)
	}
	return envelope
}

func requireUsage(t *testing.T, usage dto.Usage, prompt, cached, completion, total int) {
	t.Helper()
	want := dto.Usage{PromptTokens: prompt, CachedTokens: cached, CompletionTokens: completion, TotalTokens: total}
	if usage != want {
		t.Fatalf("usage = %+v, want %+v", usage, want)
	}
}

func requireCost(t *testing.T, cost dto.Cost, micros int64, unpriced bool) {
	t.Helper()
	if cost.AmountMicros != micros || cost.Currency != "CNY" || cost.Unpriced != unpriced {
		t.Fatalf("cost = %+v, want amount %d CNY unpriced=%v", cost, micros, unpriced)
	}
}

func TestUsageCostOnStreamedDone(t *testing.T) {
	fake := &fakeModel{reply: "streamed reply", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"hello"}`, "11111111-2222-3333-4444-555555555555").Body.String())
	done := doneEvent(t, events)
	if done.Usage == nil || done.Cost == nil {
		t.Fatalf("done event missing usage/cost: %+v", done)
	}
	requireUsage(t, *done.Usage, 1000, 400, 100, 1100)
	requireCost(t, *done.Cost, 160, false)
}

func TestUsageCostOnNonStreamingReply(t *testing.T) {
	fake := &fakeModel{reply: "plain reply", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hello"}`, "22222222-3333-4444-5555-666666666666", ""))
	if envelope.Code != 0 {
		t.Fatalf("chat code = %d: %s", envelope.Code, envelope.Message)
	}
	requireUsage(t, envelope.Data.Usage, 1000, 400, 100, 1100)
	requireCost(t, envelope.Data.Cost, 160, false)
}

func TestUsageOnInterruptIsPartial(t *testing.T) {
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
	}}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{
		root:     root,
		tools:    append(workspaceTools, terminalTool),
		approval: true,
	})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"删除 marker"}`, "33333333-4444-5555-6666-777777777777").Body.String())
	interrupt := interruptEvent(t, events)
	if interrupt.Usage == nil || interrupt.Cost == nil {
		t.Fatalf("interrupt missing usage/cost: %+v", interrupt)
	}
	// One model call happened before the tool asked for approval.
	requireUsage(t, *interrupt.Usage, 1000, 400, 100, 1100)
	requireCost(t, *interrupt.Cost, 160, false)
}

func TestMessageListCarriesAssistantUsage(t *testing.T) {
	fake := &fakeModel{reply: "hello there", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})

	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hi"}`, "44444444-5555-6666-7777-888888888888", ""))
	if envelope.Code != 0 {
		t.Fatalf("chat code = %d: %s", envelope.Code, envelope.Message)
	}

	type messageItem struct {
		ID    string     `json:"id"`
		Role  string     `json:"role"`
		Usage *dto.Usage `json:"usage"`
		Cost  *dto.Cost  `json:"cost"`
	}
	type messageList struct {
		Items []messageItem `json:"items"`
	}
	list := getAPI[messageList](t, handler, "/api/sessions/"+envelope.Data.SessionID+"/messages")
	if list.Code != 0 {
		t.Fatalf("message list code = %d: %s", list.Code, list.Message)
	}
	var assistant, user int
	for _, item := range list.Data.Items {
		switch item.Role {
		case "assistant":
			assistant++
			if item.Usage == nil || item.Cost == nil {
				t.Fatalf("assistant message missing usage/cost: %+v", item)
			}
			requireUsage(t, *item.Usage, 1000, 400, 100, 1100)
			requireCost(t, *item.Cost, 160, false)
		case "user":
			user++
			if item.Usage != nil || item.Cost != nil {
				t.Fatalf("user message carries usage: %+v", item)
			}
		}
	}
	if assistant != 1 || user != 1 {
		t.Fatalf("messages = %+v, want one user and one assistant", list.Data.Items)
	}
}

func TestSessionUsageEndpointAggregates(t *testing.T) {
	fake := &fakeModel{reply: "hello there", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})
	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hi"}`, "55555555-6666-7777-8888-999999999999", ""))
	sessionID := envelope.Data.SessionID

	usage := getAPI[dto.SessionUsageData](t, handler, "/api/sessions/"+sessionID+"/usage")
	if usage.Code != 0 {
		t.Fatalf("usage code = %d: %s", usage.Code, usage.Message)
	}
	data := usage.Data
	if data.SessionID != sessionID || data.ModelCalls != 1 {
		t.Fatalf("usage totals = %+v", data)
	}
	requireUsage(t, data.Usage, 1000, 400, 100, 1100)
	requireCost(t, data.Cost, 160, false)
	if len(data.Turns) != 1 || data.Turns[0].TurnID == "" || data.Turns[0].ModelCalls != 1 {
		t.Fatalf("turn rows = %+v", data.Turns)
	}
	if len(data.Agents) != 1 || data.Agents[0].Agent != "compose" || data.Agents[0].ModelCalls != 1 {
		t.Fatalf("agent rows = %+v", data.Agents)
	}

	missing := getAPI[map[string]any](t, handler, "/api/sessions/does-not-exist/usage")
	if missing.Code != dto.CodeBadRequest {
		t.Fatalf("unknown session code = %d, want %d", missing.Code, dto.CodeBadRequest)
	}
}

func TestCostSummaryGroupsAndValidates(t *testing.T) {
	fake := &fakeModel{reply: "hello there", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})
	envelope := decodeEnvelope(t, postChatAs(t, handler, `{"content":"hi"}`, "66666666-7777-8888-9999-000000000000", ""))
	sessionID := envelope.Data.SessionID

	for _, groupBy := range []string{"model", "agent", "session"} {
		summary := getAPI[dto.CostSummaryData](t, handler, "/api/cost/summary?group_by="+groupBy)
		if summary.Code != 0 {
			t.Fatalf("summary(%s) code = %d: %s", groupBy, summary.Code, summary.Message)
		}
		data := summary.Data
		if data.GroupBy != groupBy || data.ModelCalls != 1 || len(data.Groups) != 1 {
			t.Fatalf("summary(%s) = %+v", groupBy, data)
		}
		requireCost(t, data.Cost, 160, false)
		requireCost(t, data.Groups[0].Cost, 160, false)
		wantKey := map[string]string{"model": "test-model", "agent": "compose", "session": sessionID}[groupBy]
		if data.Groups[0].Key != wantKey || data.Groups[0].ModelCalls != 1 {
			t.Fatalf("summary(%s) group = %+v, want key %q", groupBy, data.Groups[0], wantKey)
		}
	}

	for _, path := range []string{
		"/api/cost/summary?group_by=turn",
		"/api/cost/summary?from=yesterday",
		"/api/cost/summary?to=2026-13-01T00:00:00Z",
		"/api/cost/summary?from=2026-12-08T00:00:00Z&to=2026-12-07T00:00:00Z",
	} {
		bad := getAPI[map[string]any](t, handler, path)
		if bad.Code != dto.CodeBadRequest {
			t.Fatalf("%s code = %d, want %d", path, bad.Code, dto.CodeBadRequest)
		}
	}
}

func TestTraceListAndSpanTree(t *testing.T) {
	const requestID = "77777777-8888-9999-0000-111111111111"
	fake := &fakeModel{reply: "hello there", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{})
	events := parseSSE(t, postStreamAs(t, handler, `{"content":"hi"}`, requestID).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	doneEvent(t, events)

	traceID := traceHex(requestID)
	list := getAPI[dto.TraceListData](t, handler, "/api/traces?session_id="+url.QueryEscape(sessionID)+"&limit=10")
	if list.Code != 0 {
		t.Fatalf("trace list code = %d: %s", list.Code, list.Message)
	}
	if len(list.Data.Items) != 1 {
		t.Fatalf("traces = %+v, want 1", list.Data.Items)
	}
	item := list.Data.Items[0]
	if item.TraceID != traceID || item.SessionID != sessionID || item.Status != "ok" {
		t.Fatalf("trace item = %+v", item)
	}
	if item.TurnID == "" || item.EndedAt.Before(item.StartedAt) || item.ModelCalls != 1 {
		t.Fatalf("trace item timing/calls = %+v", item)
	}
	requireCost(t, item.Cost, 160, false)

	detail := getAPI[dto.TraceDetailData](t, handler, "/api/traces/"+traceID)
	if detail.Code != 0 {
		t.Fatalf("trace detail code = %d: %s", detail.Code, detail.Message)
	}
	if detail.Data.TraceID != traceID || detail.Data.SessionID != sessionID || detail.Data.TurnID != item.TurnID {
		t.Fatalf("trace detail = %+v", detail.Data)
	}
	if len(detail.Data.Spans) != 1 {
		t.Fatalf("span roots = %+v, want 1", detail.Data.Spans)
	}
	root := detail.Data.Spans[0]
	if root.Name != "HTTP POST /api/chat/stream" || root.ParentSpanID != "" || root.Kind != "server" {
		t.Fatalf("root span = %+v", root)
	}
	if root.Status != "ok" || len(root.Attributes) == 0 {
		t.Fatalf("root span status/attributes = %+v", root)
	}
	turn := childSpan(t, root, "turn")
	agentSpan := childSpan(t, turn, "agent.compose")
	model := childSpan(t, agentSpan, "model.call")
	if model.Model != "test-model" || model.DurationMS < 0 {
		t.Fatalf("model span = %+v", model)
	}

	// The envelope's trace_id is the raw request ID, so a client holding either
	// form must reach the same trace.
	for _, id := range []string{traceID, requestID} {
		byRaw := getAPI[dto.TraceDetailData](t, handler, "/api/traces/"+url.QueryEscape(id))
		if byRaw.Code != 0 || byRaw.Data.TraceID != traceID || len(byRaw.Data.Spans) != 1 {
			t.Fatalf("trace detail by %q = code %d data %+v", id, byRaw.Code, byRaw.Data)
		}
	}

	// parent_span_id is part of the span shape even when a root has no parent.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/traces/"+traceID, nil))
	var raw struct {
		Data struct {
			Spans []map[string]json.RawMessage `json:"spans"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw trace detail: %v", err)
	}
	if _, ok := raw.Data.Spans[0]["parent_span_id"]; !ok {
		t.Fatalf("root span JSON has no parent_span_id: %s", rec.Body.String())
	}

	for _, path := range []string{
		"/api/traces/00000000000000000000000000000000",
		"/api/traces?session_id=" + url.QueryEscape(sessionID) + "&limit=0",
		"/api/traces?session_id=" + url.QueryEscape(sessionID) + "&limit=1000",
		"/api/traces",
	} {
		bad := getAPI[map[string]any](t, handler, path)
		if bad.Code != dto.CodeBadRequest {
			t.Fatalf("%s code = %d, want %d", path, bad.Code, dto.CodeBadRequest)
		}
	}
}

func childSpan(t *testing.T, parent dto.SpanItem, name string) dto.SpanItem {
	t.Helper()
	for _, child := range parent.Children {
		if child.Name == name {
			if child.ParentSpanID != parent.SpanID {
				t.Fatalf("%s parent = %q, want %q", name, child.ParentSpanID, parent.SpanID)
			}
			return child
		}
	}
	t.Fatalf("span %q missing under %q: %+v", name, parent.Name, parent.Children)
	return dto.SpanItem{}
}

func TestUnpricedModelReportsZeroAndFlag(t *testing.T) {
	fake := &fakeModel{reply: "hello there", usage: schemaUsage()}
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{noPrices: true})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"hi"}`, "88888888-9999-0000-1111-222222222222").Body.String())
	sessionID := sessionIDFromEvents(t, events)
	done := doneEvent(t, events)
	if done.Cost == nil || done.Usage == nil {
		t.Fatalf("done missing usage/cost: %+v", done)
	}
	requireCost(t, *done.Cost, 0, true)
	requireUsage(t, *done.Usage, 1000, 400, 100, 1100)

	usage := getAPI[dto.SessionUsageData](t, handler, "/api/sessions/"+sessionID+"/usage")
	if usage.Code != 0 {
		t.Fatalf("usage code = %d: %s", usage.Code, usage.Message)
	}
	requireCost(t, usage.Data.Cost, 0, true)

	summary := getAPI[dto.CostSummaryData](t, handler, "/api/cost/summary?group_by=model")
	if summary.Code != 0 {
		t.Fatalf("summary code = %d: %s", summary.Code, summary.Message)
	}
	if len(summary.Data.Groups) != 1 || summary.Data.Groups[0].UnpricedCalls != 1 {
		t.Fatalf("summary groups = %+v", summary.Data.Groups)
	}
	if summary.Data.UnpricedCalls != 1 {
		t.Fatalf("summary totals unpriced_calls = %d, want 1", summary.Data.UnpricedCalls)
	}
	requireCost(t, summary.Data.Groups[0].Cost, 0, true)
}

func TestResumedTurnAggregatesUnderOneTurn(t *testing.T) {
	const firstRequestID = "99999999-0000-1111-2222-333333333333"
	const secondRequestID = "00000000-1111-2222-3333-444444444444"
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
	handler, _ := newTelemetryRouter(t, fake, telemetryRouterSpec{
		root:     root,
		tools:    append(workspaceTools, terminalTool),
		approval: true,
	})

	events := parseSSE(t, postStreamAs(t, handler, `{"content":"删除 marker"}`, firstRequestID).Body.String())
	sessionID := sessionIDFromEvents(t, events)
	interrupt := interruptEvent(t, events)
	resumed := parseSSE(t, postResumeAs(t, handler, sessionID, interrupt.ApprovalID, "approve", secondRequestID).Body.String())
	done := doneEvent(t, resumed)
	if done.Usage == nil || done.Cost == nil {
		t.Fatalf("resume done missing usage/cost: %+v", done)
	}
	requireUsage(t, *done.Usage, 1000, 400, 100, 1100)
	requireCost(t, *done.Cost, 160, false)

	usage := getAPI[dto.SessionUsageData](t, handler, "/api/sessions/"+sessionID+"/usage")
	if usage.Code != 0 {
		t.Fatalf("usage code = %d: %s", usage.Code, usage.Message)
	}
	if len(usage.Data.Turns) != 1 {
		t.Fatalf("turn rows = %+v, want one resumed turn", usage.Data.Turns)
	}
	turn := usage.Data.Turns[0]
	if turn.TurnID != interrupt.CheckpointID || turn.ModelCalls != 2 {
		t.Fatalf("turn row = %+v", turn)
	}
	requireUsage(t, turn.Usage, 2000, 800, 200, 2200)
	requireCost(t, turn.Cost, 320, false)
	if usage.Data.ModelCalls != 2 {
		t.Fatalf("session model calls = %d, want 2", usage.Data.ModelCalls)
	}

	list := getAPI[dto.TraceListData](t, handler, "/api/traces?session_id="+url.QueryEscape(sessionID))
	if len(list.Data.Items) != 2 {
		t.Fatalf("traces = %+v, want 2 (interrupted + resumed)", list.Data.Items)
	}
	for _, item := range list.Data.Items {
		if item.TurnID != interrupt.CheckpointID {
			t.Fatalf("trace turn id = %q, want %q", item.TurnID, interrupt.CheckpointID)
		}
	}
}
