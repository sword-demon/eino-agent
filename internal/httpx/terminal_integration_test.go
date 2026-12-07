package httpx_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/store"
	workspacetool "eino-agent/internal/tool"
)

func newTerminalRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
	t.Helper()
	workspaceTools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	terminalTool, err := workspacetool.NewTerminalTool(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build terminal tool: %v", err)
	}
	tools := append(workspaceTools, terminalTool)
	return newTestRouterWithHeartbeat(t, chatModel, 0, tools...)
}

type terminalPayload struct {
	Content       string `json:"content"`
	ExitCode      int    `json:"exit_code"`
	DurationMS    int64  `json:"duration_ms"`
	Truncated     bool   `json:"truncated"`
	TimedOut      bool   `json:"timed_out"`
	NeedsApproval bool   `json:"needs_approval"`
	Error         string `json:"error"`
	Code          int    `json:"code"`
}

func terminalResultEvent(t *testing.T, events []sseEvent) (sseEvent, terminalPayload) {
	t.Helper()
	var result sseEvent
	for _, event := range events {
		if event.Type == "tool_result" && event.Name == "terminal_exec" {
			result = event
		}
	}
	if result.Result == "" {
		t.Fatalf("terminal result event missing: %+v", events)
	}
	var payload terminalPayload
	if err := json.Unmarshal([]byte(result.Result), &payload); err != nil {
		t.Fatalf("decode terminal result: %v", err)
	}
	return result, payload
}

func TestTerminalExecStreamsSafeCommand(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wantDir, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-terminal", "terminal_exec", `{"command":"pwd","workdir":"sub"}`),
		schema.AssistantMessage("命令执行完成。", nil),
	}}
	handler, _ := newTerminalRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"查看当前目录"}`)
	events := parseSSE(t, rec.Body.String())
	resultEvent, payload := terminalResultEvent(t, events)
	if payload.ExitCode != 0 || payload.TimedOut || payload.NeedsApproval {
		t.Fatalf("terminal payload = %+v", payload)
	}
	if strings.TrimSpace(payload.Content) != wantDir {
		t.Fatalf("pwd = %q, want %q", strings.TrimSpace(payload.Content), wantDir)
	}
	if resultEvent.DurationMS == nil {
		t.Fatalf("tool_result missing duration_ms: %+v", resultEvent)
	}
	var call sseEvent
	for _, event := range events {
		if event.Type == "tool_call" && event.Name == "terminal_exec" {
			call = event
		}
	}
	if call.Arguments == "" || !strings.Contains(call.Arguments, `"pwd"`) {
		t.Fatalf("tool_call arguments = %q", call.Arguments)
	}
}

func TestTerminalExecTimeoutBecomesToolResult(t *testing.T) {
	root := t.TempDir()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-timeout", "terminal_exec", `{"command":"sleep 5","timeout_seconds":1}`),
		schema.AssistantMessage("命令超时。", nil),
	}}
	handler, _ := newTerminalRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"运行长命令"}`)
	resultEvent, payload := terminalResultEvent(t, parseSSE(t, rec.Body.String()))
	if !payload.TimedOut || payload.Code != 408 || payload.ExitCode != -1 {
		t.Fatalf("terminal payload = %+v", payload)
	}
	if !strings.Contains(payload.Error, "timed out") || !strings.Contains(resultEvent.Error, "timed out") {
		t.Fatalf("timeout error = %q / %q", payload.Error, resultEvent.Error)
	}
}

func TestTerminalExecRejectsOutsideWorkdirInIntegration(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-outside", "terminal_exec", `{"command":"touch escaped.txt","workdir":`+strconvQuote(outside)+`}`),
		schema.AssistantMessage("无法执行。", nil),
	}}
	handler, _ := newTerminalRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"在外部目录执行"}`)
	resultEvent, payload := terminalResultEvent(t, parseSSE(t, rec.Body.String()))
	if payload.Code != 403 || resultEvent.Code != 403 {
		t.Fatalf("result = %+v / %+v, want 403", resultEvent, payload)
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("command ran outside workspace: %v", err)
	}
}

func TestTerminalExecDestructiveRequiresApproval(t *testing.T) {
	root := t.TempDir()
	build := filepath.Join(root, "build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(build, "marker")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf build"}`),
		schema.AssistantMessage("该命令需要审批。", nil),
	}}
	handler, _ := newTerminalRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"删除构建目录"}`)
	resultEvent, payload := terminalResultEvent(t, parseSSE(t, rec.Body.String()))
	if !payload.NeedsApproval || payload.Code != 409 || resultEvent.Code != 409 {
		t.Fatalf("result = %+v / %+v, want approval refusal", resultEvent, payload)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("destructive command executed: %v", err)
	}
}

func TestTerminalExecRedactsOutputInSSE(t *testing.T) {
	const secret = "{{SECRET_j83mdk2p}}"
	root := t.TempDir()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-redact", "terminal_exec", `{"command":"printf 'api_key=`+secret+`\\n'"}`),
		schema.AssistantMessage("已执行。", nil),
	}}
	handler, _ := newTerminalRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"打印配置"}`)
	body := rec.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("SSE leaked terminal secret:\n%s", body)
	}
	_, payload := terminalResultEvent(t, parseSSE(t, body))
	if !strings.Contains(payload.Content, "[REDACTED]") {
		t.Fatalf("terminal output was not redacted: %q", payload.Content)
	}
}
