package httpx_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

const (
	qaEvidenceAnswer = "Hello 定义在 internal/app/main.go:3，返回 hello。"
	qaMissingAnswer  = "没有找到证据，无法确认。"
)

func TestProjectQAFollowupAnswersWithEvidence(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	report := repoReport()
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-analyze", "repo_analyzer", `{"request":"分析这个仓库"}`),
		toolCallMessage("call-scan", "project_scan", `{"path":"."}`),
		schema.AssistantMessage(report, nil),
		toolCallMessage("call-qa", "project_qa", `{"request":"Hello 函数在哪里？"}`),
		toolCallMessage("call-search", "project_search", `{"query":"func Hello"}`),
		schema.AssistantMessage(qaEvidenceAnswer, nil),
	}}
	handler, st := newSubAgentRouter(t, fake, root)

	first := parseSSE(t, postStream(t, handler, `{"content":"分析这个仓库"}`).Body.String())
	sessionID := doneSessionID(t, first)
	if sessionID == "" {
		t.Fatal("first turn missing session id")
	}

	body := fmt.Sprintf(`{"session_id":%q,"content":"Hello 函数在哪里？"}`, sessionID)
	rec := postStream(t, handler, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	events := parseSSE(t, rec.Body.String())

	var answer strings.Builder
	var done sseEvent
	var qaObserves int
	for index, event := range events {
		switch event.Type {
		case "observe":
			if event.AgentName == "project_qa" {
				qaObserves++
				if event.Message == "" {
					t.Fatalf("empty project_qa observe: %+v", event)
				}
			}
		case "delta":
			answer.WriteString(event.Content)
		case "done":
			if index != len(events)-1 {
				t.Fatalf("done is not last: %+v", events)
			}
			done = event
		}
	}
	if qaObserves == 0 {
		t.Fatalf("missing project_qa observe: %+v", events)
	}
	if answer.String() != qaEvidenceAnswer {
		t.Fatalf("answer = %q, want %q", answer.String(), qaEvidenceAnswer)
	}
	if !strings.Contains(answer.String(), "internal/app/main.go:3") {
		t.Fatalf("answer missing path:line: %q", answer.String())
	}
	if done.SessionID != sessionID {
		t.Fatalf("done session = %q, want %q", done.SessionID, sessionID)
	}

	messages, err := st.ListMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 4 || messages[3].Content != qaEvidenceAnswer {
		t.Fatalf("messages = %+v, want persisted QA answer", messages)
	}

	inputs := fake.allInputs()
	if len(inputs) != 6 {
		t.Fatalf("model calls = %d, want 6: %+v", len(inputs), inputs)
	}
	if !inputContains(inputs[0], "repo_analyzer") || !inputContains(inputs[0], "project_qa") {
		t.Fatalf("main prompt missing sub-agent routes: %+v", inputs[0])
	}
	if !inputContains(inputs[0], "当前项目路径："+root) {
		t.Fatalf("first input missing project path: %+v", inputs[0])
	}
	if !inputContains(inputs[3], "分析这个仓库") || !inputContains(inputs[3], "## 项目概览") {
		t.Fatalf("follow-up input missing first turn history: %+v", inputs[3])
	}
	if !inputContains(inputs[3], "Hello 函数在哪里") || !inputContains(inputs[3], "当前项目路径："+root) {
		t.Fatalf("follow-up input missing question or project path: %+v", inputs[3])
	}
	if !inputContains(inputs[4], "没有找到证据") || !inputContains(inputs[4], "Hello 函数在哪里") {
		t.Fatalf("project_qa input missing instruction or request: %+v", inputs[4])
	}
	if !inputContainsTool(inputs[5], "project_search") {
		t.Fatalf("project_qa input missing search result: %+v", inputs[5])
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 6 {
		t.Fatalf("tool snapshots = %d, want 6", len(toolSets))
	}
	if !slices.Contains(toolSets[0], "repo_analyzer") || !slices.Contains(toolSets[0], "project_qa") {
		t.Fatalf("main tools = %v, want both sub-agents", toolSets[0])
	}
	for _, index := range []int{1, 2, 4, 5} {
		assertReadOnlyToolSet(t, toolSets[index], index)
	}
}

func TestProjectQASaysWhenEvidenceMissing(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-qa", "project_qa", `{"request":"这个仓库有数据库迁移吗？"}`),
		toolCallMessage("call-search", "project_search", `{"query":"database migration"}`),
		schema.AssistantMessage(qaMissingAnswer, nil),
	}}
	handler, st := newSubAgentRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"这个仓库有数据库迁移吗？"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	events := parseSSE(t, rec.Body.String())

	var answer strings.Builder
	var done sseEvent
	var qaObserves int
	for _, event := range events {
		switch event.Type {
		case "observe":
			if event.AgentName == "project_qa" {
				qaObserves++
			}
		case "delta":
			answer.WriteString(event.Content)
		case "done":
			done = event
		}
	}
	if qaObserves == 0 {
		t.Fatalf("missing project_qa observe: %+v", events)
	}
	if answer.String() != qaMissingAnswer {
		t.Fatalf("answer = %q, want %q", answer.String(), qaMissingAnswer)
	}
	if done.SessionID == "" {
		t.Fatalf("done missing session id: %+v", done)
	}

	messages, err := st.ListMessages(context.Background(), done.SessionID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	if len(messages) != 2 || messages[1].Content != qaMissingAnswer {
		t.Fatalf("messages = %+v, want persisted missing-evidence answer", messages)
	}

	inputs := fake.allInputs()
	if len(inputs) != 3 {
		t.Fatalf("model calls = %d, want 3: %+v", len(inputs), inputs)
	}
	if !inputContains(inputs[0], "当前项目路径："+root) || !inputContains(inputs[0], "project_qa") {
		t.Fatalf("main input missing project path or route: %+v", inputs[0])
	}
	if !inputContains(inputs[1], "没有找到证据") {
		t.Fatalf("project_qa input missing evidence policy: %+v", inputs[1])
	}
	if !inputContainsTool(inputs[2], "project_search") {
		t.Fatalf("project_qa input missing search result: %+v", inputs[2])
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 3 {
		t.Fatalf("tool snapshots = %d, want 3", len(toolSets))
	}
	assertReadOnlyToolSet(t, toolSets[1], 1)
	assertReadOnlyToolSet(t, toolSets[2], 2)
}

func doneSessionID(t *testing.T, events []sseEvent) string {
	t.Helper()
	for _, event := range events {
		if event.Type == "done" {
			return event.SessionID
		}
	}
	return ""
}

func assertReadOnlyToolSet(t *testing.T, set []string, index int) {
	t.Helper()
	for _, name := range []string{"project_scan", "project_search", "read_files"} {
		if !slices.Contains(set, name) {
			t.Fatalf("child tools %d missing %s: %v", index, name, set)
		}
	}
	if slices.Contains(set, "repo_analyzer") || slices.Contains(set, "project_qa") || slices.Contains(set, "terminal_exec") || slices.Contains(set, "http_request") {
		t.Fatalf("child tools %d expose forbidden tool: %v", index, set)
	}
	if len(set) != 3 {
		t.Fatalf("child tools %d = %v, want exactly 3 read-only tools", index, set)
	}
}
