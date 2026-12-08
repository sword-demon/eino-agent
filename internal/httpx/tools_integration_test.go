package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
	workspacetool "eino-agent/internal/tool"
)

type scriptedModel struct {
	mu     sync.Mutex
	usage  *schema.TokenUsage
	steps  []*schema.Message
	reply  func(call int, tools []string) *schema.Message
	inputs [][]*schema.Message
	tools  [][]string
}

func (m *scriptedModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.withUsage(m.next(input, opts...)), nil
}

func (m *scriptedModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message := m.withUsage(m.next(input, opts...))
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		if message != nil {
			writer.Send(message, nil)
		}
	}()
	return reader, nil
}

func (m *scriptedModel) withUsage(message *schema.Message) *schema.Message {
	if message != nil && m.usage != nil {
		if message.ResponseMeta == nil {
			message.ResponseMeta = &schema.ResponseMeta{}
		}
		message.ResponseMeta.Usage = m.usage
	}
	return message
}

func (m *scriptedModel) next(input []*schema.Message, opts ...model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inputs = append(m.inputs, append([]*schema.Message(nil), input...))
	common := model.GetCommonOptions(nil, opts...)
	names := make([]string, 0, len(common.Tools))
	for _, toolInfo := range common.Tools {
		names = append(names, toolInfo.Name)
	}
	m.tools = append(m.tools, names)
	if m.reply != nil {
		return m.reply(len(m.tools), names)
	}
	if len(m.steps) == 0 {
		return schema.AssistantMessage("完成", nil)
	}
	message := m.steps[0]
	m.steps = m.steps[1:]
	return message
}

func (m *scriptedModel) allInputs() [][]*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*schema.Message(nil), m.inputs...)
}

func (m *scriptedModel) toolNames() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]string, len(m.tools))
	for i, names := range m.tools {
		out[i] = append([]string(nil), names...)
	}
	return out
}

func toolCallMessage(id, name, arguments string) *schema.Message {
	index := 0
	return schema.AssistantMessage("", []schema.ToolCall{{
		Index: &index,
		ID:    id,
		Type:  "function",
		Function: schema.FunctionCall{
			Name:      name,
			Arguments: arguments,
		},
	}})
}

func newToolRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
	t.Helper()
	tools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	return newTestRouterWithHeartbeat(t, chatModel, 0, tools...)
}

func TestChatStreamRunsScanReadAndAnswersWithToolEvents(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		toolCallMessage("call-read", "read_files", `{"path":"internal","files":[{"file_path":"app/main.go"}]}`),
		schema.AssistantMessage("入口在 internal/app/main.go，Hello 返回 hello。", nil),
	}}
	handler, st := newToolRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"分析项目入口"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	events := parseSSE(t, rec.Body.String())

	var tools []sseEvent
	var answer strings.Builder
	var done sseEvent
	for index, event := range events {
		switch event.Type {
		case "tool_call", "tool_result":
			tools = append(tools, event)
		case "delta":
			answer.WriteString(event.Content)
		case "done":
			if index != len(events)-1 {
				t.Fatalf("done is not the last event: %+v", events)
			}
			done = event
		}
	}
	if len(tools) != 4 {
		t.Fatalf("tool events = %d, want 4: %+v", len(tools), events)
	}
	wantTools := []struct {
		eventType string
		name      string
		callID    string
	}{
		{"tool_call", "project_scan", "call-scan"},
		{"tool_result", "project_scan", "call-scan"},
		{"tool_call", "read_files", "call-read"},
		{"tool_result", "read_files", "call-read"},
	}
	for index, want := range wantTools {
		got := tools[index]
		if got.Type != want.eventType || got.Name != want.name || got.CallID != want.callID {
			t.Fatalf("tool event %d = %+v, want %+v", index, got, want)
		}
	}
	if !strings.Contains(tools[0].Arguments, `"path"`) {
		t.Fatalf("tool_call arguments = %q", tools[0].Arguments)
	}
	if !strings.Contains(tools[1].Result, "internal") || !strings.Contains(tools[1].Result, "main.go") {
		t.Fatalf("scan result missing workspace tree: %s", tools[1].Result)
	}
	if !strings.Contains(tools[3].Result, "func Hello") || !strings.Contains(tools[3].Result, "internal/app/main.go") {
		t.Fatalf("read result missing file content: %s", tools[3].Result)
	}
	if tools[1].DurationMS == nil || tools[3].DurationMS == nil {
		t.Fatalf("tool_result must include duration_ms: %+v", tools)
	}
	if answer.String() != "入口在 internal/app/main.go，Hello 返回 hello。" {
		t.Fatalf("answer = %q", answer.String())
	}
	if done.SessionID == "" || done.MessageID == "" {
		t.Fatalf("done event missing ids: %+v", done)
	}

	messages, err := st.ListMessages(context.Background(), done.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 || messages[1].Role != store.RoleAssistant {
		t.Fatalf("messages = %+v", messages)
	}
	if messages[1].Content != answer.String() {
		t.Fatalf("persisted answer = %q", messages[1].Content)
	}

	var replay []map[string]any
	if err := json.Unmarshal([]byte(messages[1].RenderEvents), &replay); err != nil {
		t.Fatalf("decode render_events: %v", err)
	}
	types := make([]string, 0, len(replay))
	for _, event := range replay {
		types = append(types, event["type"].(string))
	}
	joined := strings.Join(types, ",")
	if !strings.Contains(joined, "tool_call") || !strings.Contains(joined, "tool_result") {
		t.Fatalf("render_events missing tool events: %v", types)
	}
	if strings.Contains(joined, "delta") {
		t.Fatalf("render_events must not contain delta: %v", types)
	}

	inputs := fake.allInputs()
	if len(inputs) < 3 {
		t.Fatalf("model calls = %d, want at least 3", len(inputs))
	}
	lastInput := inputs[len(inputs)-1]
	var sawToolMessage bool
	for _, message := range lastInput {
		if message.Role == schema.Tool && strings.Contains(message.Content, "func Hello") {
			sawToolMessage = true
		}
	}
	if !sawToolMessage {
		t.Fatalf("final model input missing tool evidence: %+v", lastInput)
	}
}

func TestToolResultsRedactSecretsBeforeModelAndSSE(t *testing.T) {
	const secret = "sk-live-SUPERSECRET1234567890"
	root := t.TempDir()
	writeWorkspaceFile(t, root, "secret.txt", "before\nAPI_KEY = \""+secret+"\"\nafter\n")
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-read", "read_files", `{"files":[{"file_path":"secret.txt"}]}`),
		schema.AssistantMessage("已读取配置。", nil),
	}}
	handler, _ := newToolRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"读取配置"}`)
	body := rec.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("SSE leaked the secret:\n%s", body)
	}
	events := parseSSE(t, body)
	var readResult sseEvent
	for _, event := range events {
		if event.Type == "tool_result" && event.Name == "read_files" {
			readResult = event
		}
	}
	if readResult.Result == "" || !strings.Contains(readResult.Result, "[REDACTED]") {
		t.Fatalf("tool result was not redacted: %+v", readResult)
	}

	for _, input := range fake.allInputs() {
		for _, message := range input {
			if strings.Contains(message.Content, secret) {
				t.Fatalf("model input leaked the secret: %+v", message)
			}
		}
	}
}

func TestToolPathEscapeReturns403AndNeverReadsFile(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("TOP-SECRET-OUTSIDE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-escape", "read_files", `{"files":[{"file_path":`+strconvQuote(outside)+`}]}`),
		schema.AssistantMessage("无法读取工作区外的文件。", nil),
	}}
	handler, _ := newToolRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"读取外部文件"}`)
	body := rec.Body.String()
	if strings.Contains(body, "TOP-SECRET-OUTSIDE") {
		t.Fatalf("SSE leaked outside file content:\n%s", body)
	}
	var result sseEvent
	for _, event := range parseSSE(t, body) {
		if event.Type == "tool_result" && event.Name == "read_files" {
			result = event
		}
	}
	if result.Code != 403 || !strings.Contains(result.Error, "outside workspace") {
		t.Fatalf("tool_result = %+v, want 403 outside workspace", result)
	}
	if strings.Contains(result.Result, "TOP-SECRET-OUTSIDE") {
		t.Fatalf("tool result leaked outside content: %s", result.Result)
	}
}

func writeWorkspaceFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func strconvQuote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
