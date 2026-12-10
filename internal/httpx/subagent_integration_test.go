package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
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
	workspacetool "eino-agent/internal/tool"
)

var reportHeadings = []string{
	"## 项目概览",
	"## 技术栈",
	"## 目录结构",
	"## 核心模块",
	"## 关键流程",
	"## 数据模型",
	"## Mermaid 架构图",
	"## 上手建议",
}

func repoReport() string {
	return strings.Join([]string{
		"## 项目概览",
		"一个用于测试的 Go 项目。",
		"## 技术栈",
		"Go。",
		"## 目录结构",
		"internal/app 包含入口实现。",
		"## 核心模块",
		"internal/app/main.go 提供 Hello。",
		"## 关键流程",
		"调用 Hello 返回 hello。",
		"## 数据模型",
		"未发现数据模型。",
		"## Mermaid 架构图",
		"```mermaid",
		"graph TD",
		"  A[main] --> B[Hello]",
		"```",
		"## 上手建议",
		"从 internal/app/main.go:1 开始阅读。",
	}, "\n")
}

func TestSubAgentAnalyzesRepoAndReturnsDirectly(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	report := repoReport()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-agent", "repo_analyzer", `{"request":"分析这个仓库"}`),
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		schema.AssistantMessage(report, nil),
	}}
	handler, st := newSubAgentRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"分析这个仓库"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	events := parseSSE(t, rec.Body.String())

	var observes []sseEvent
	var answer strings.Builder
	var done sseEvent
	for index, event := range events {
		switch event.Type {
		case "observe":
			observes = append(observes, event)
		case "delta":
			answer.WriteString(event.Content)
		case "done":
			if index != len(events)-1 {
				t.Fatalf("done is not the last event: %+v", events)
			}
			done = event
		}
	}
	if len(observes) == 0 {
		t.Fatalf("missing observe events: %+v", events)
	}
	if observes[0].AgentName != "repo_analyzer" || observes[0].Message == "" {
		t.Fatalf("observe event = %+v, want repo_analyzer progress", observes[0])
	}
	if answer.String() != report {
		t.Fatalf("answer = %q, want %q", answer.String(), report)
	}
	for _, heading := range reportHeadings {
		if count := strings.Count(answer.String(), heading); count != 1 {
			t.Fatalf("heading %q appears %d times", heading, count)
		}
	}
	if !strings.Contains(answer.String(), "internal/app/main.go:1") {
		t.Fatalf("answer missing path:line citation: %q", answer.String())
	}
	if done.SessionID == "" || done.MessageID == "" {
		t.Fatalf("done event missing ids: %+v", done)
	}

	messages, err := st.ListMessages(context.Background(), done.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 || messages[1].Role != store.RoleAssistant || messages[1].Content != report {
		t.Fatalf("messages = %+v, want persisted report", messages)
	}
	var replay []map[string]any
	if err := json.Unmarshal([]byte(messages[1].RenderEvents), &replay); err != nil {
		t.Fatalf("decode render_events: %v", err)
	}
	hasObserve := false
	for _, event := range replay {
		if event["type"] == "observe" && event["agent_name"] == "repo_analyzer" {
			hasObserve = true
		}
	}
	if !hasObserve {
		t.Fatalf("render_events missing observe: %s", messages[1].RenderEvents)
	}

	inputs := fake.allInputs()
	if len(inputs) != 3 {
		t.Fatalf("model calls = %d, want 3 (main once, child twice): %+v", len(inputs), inputs)
	}
	if !inputContains(inputs[0], "repo_analyzer") {
		t.Fatalf("main input missing repo_analyzer route: %+v", inputs[0])
	}
	if !inputContains(inputs[1], "项目概览") {
		t.Fatalf("child input missing repo_analyzer instruction: %+v", inputs[1])
	}
	if !inputContainsTool(inputs[2], "project_scan") {
		t.Fatalf("child input missing scan result: %+v", inputs[2])
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 3 {
		t.Fatalf("tool snapshots = %d, want 3: %+v", len(toolSets), toolSets)
	}
	if !slices.Contains(toolSets[0], "repo_analyzer") {
		t.Fatalf("main tools missing repo_analyzer: %v", toolSets[0])
	}
	for index := 1; index < len(toolSets); index++ {
		assertReadOnlyToolSet(t, toolSets[index], index)
	}
}

func TestSubAgentChatReturnsReportDirectly(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n")
	report := repoReport()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-agent", "repo_analyzer", `{"request":"分析这个仓库"}`),
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		schema.AssistantMessage(report, nil),
	}}
	handler, _ := newSubAgentRouter(t, fake, root)

	envelope := decodeEnvelope(t, postChat(t, handler, `{"content":"分析这个仓库"}`, nil))
	if envelope.Code != 0 {
		t.Fatalf("code = %d, message = %s", envelope.Code, envelope.Message)
	}
	if envelope.Data.Content != report {
		t.Fatalf("content = %q, want report", envelope.Data.Content)
	}
	if calls := len(fake.allInputs()); calls != 3 {
		t.Fatalf("model calls = %d, want 3", calls)
	}
}

// canonicalPath resolves symlinks (t.TempDir sits under /var on macOS, which
// resolves to /private/var) so assertions match the workspace root the router
// reports, which is the resolved one the tools operate on.
func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	return resolved
}

func newSubAgentRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	tools, err := workspacetool.NewWorkspaceTools(root, workspacetool.DefaultLimits())
	if err != nil {
		t.Fatalf("build workspace tools: %v", err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	assistant, err := agent.NewWithSubAgents(context.Background(), chatModel, "You are a test assistant.", 4, tools,
		agent.SubAgent{
			Name:          "repo_analyzer",
			Description:   "分析工作区仓库并输出结构化报告",
			Instruction:   agent.RepoAnalyzerInstruction,
			MaxIterations: 20,
			Tools:         tools,
		},
		agent.SubAgent{
			Name:          "project_qa",
			Description:   "基于仓库代码回答具体模块、函数或流程的追问",
			Instruction:   agent.ProjectQAInstruction,
			MaxIterations: 10,
			Tools:         tools,
		},
	)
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
		Build:         dto.BuildInfo{Version: "test-version", Commit: "test-commit", BuiltAt: "2026-12-07T00:00:00Z"},
		MaxBodyBytes:  1 << 20,
	})
	return h, st
}

func inputContains(input []*schema.Message, substring string) bool {
	for _, message := range input {
		if strings.Contains(message.Content, substring) {
			return true
		}
	}
	return false
}

func inputContainsTool(input []*schema.Message, name string) bool {
	for _, message := range input {
		if message.Role == schema.Tool && message.ToolName == name {
			return true
		}
	}
	return false
}
