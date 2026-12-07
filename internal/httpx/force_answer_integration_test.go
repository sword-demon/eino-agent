package httpx_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// adaptiveModel decides each reply from the tools visible on that call and
// records every input so tests can assert what the agent actually saw.
type adaptiveModel struct {
	mu     sync.Mutex
	reply  func(call int, tools []string) *schema.Message
	inputs [][]*schema.Message
	tools  [][]string
}

func (m *adaptiveModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.next(input, opts...), nil
}

func (m *adaptiveModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	message := m.next(input, opts...)
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		if message != nil {
			writer.Send(message, nil)
		}
	}()
	return reader, nil
}

func (m *adaptiveModel) next(input []*schema.Message, opts ...model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	common := model.GetCommonOptions(nil, opts...)
	names := make([]string, 0, len(common.Tools))
	for _, toolInfo := range common.Tools {
		names = append(names, toolInfo.Name)
	}
	m.inputs = append(m.inputs, append([]*schema.Message(nil), input...))
	m.tools = append(m.tools, names)
	return m.reply(len(m.tools), names)
}

func (m *adaptiveModel) allInputs() [][]*schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*schema.Message(nil), m.inputs...)
}

func (m *adaptiveModel) toolNames() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]string, len(m.tools))
	for i, names := range m.tools {
		out[i] = append([]string(nil), names...)
	}
	return out
}

func answerAndDone(t *testing.T, events []sseEvent) (string, sseEvent) {
	t.Helper()
	var answer strings.Builder
	for _, event := range events {
		if event.Type == "delta" {
			answer.WriteString(event.Content)
		}
	}
	done := doneEvent(t, events)
	if last := events[len(events)-1]; last.Type != "done" {
		t.Fatalf("last event = %+v, want done", last)
	}
	return answer.String(), done
}

func inputHasSystemMessage(input []*schema.Message, substring string) bool {
	for _, message := range input {
		if message.Role == schema.System && strings.Contains(message.Content, substring) {
			return true
		}
	}
	return false
}

func TestForceAnswerComposeAgentStopsToolsBeforeLimit(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n")
	const answer = "项目入口在 internal/app/main.go。"
	fake := &adaptiveModel{reply: func(call int, tools []string) *schema.Message {
		if len(tools) == 0 {
			return schema.AssistantMessage(answer, nil)
		}
		return toolCallMessage(fmt.Sprintf("call-%d", call), "project_scan", `{"path":"."}`)
	}}
	handler, _ := newToolRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"分析项目入口"}`).Body.String())
	got, done := answerAndDone(t, events)
	if got != answer {
		t.Fatalf("answer = %q, want %q", got, answer)
	}
	if done.SessionID == "" || done.MessageID == "" {
		t.Fatalf("done event missing ids: %+v", done)
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 4 {
		t.Fatalf("model calls = %d, want 4 (compose max iterations): %+v", len(toolSets), toolSets)
	}
	for index := 0; index < 3; index++ {
		if len(toolSets[index]) == 0 {
			t.Fatalf("model call %d lost its tools before the limit: %+v", index, toolSets)
		}
	}
	if len(toolSets[3]) != 0 {
		t.Fatalf("last model call still exposes tools: %v", toolSets[3])
	}
	if !inputHasSystemMessage(fake.allInputs()[3], "直接回答") {
		t.Fatalf("last model input missing direct-answer system message: %+v", fake.allInputs()[3])
	}
}

func TestForceAnswerSubAgentStopsToolsBeforeLimit(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n")
	report := repoReport()
	fake := &adaptiveModel{reply: func(call int, tools []string) *schema.Message {
		if slices.Contains(tools, "repo_analyzer") {
			return toolCallMessage(fmt.Sprintf("call-%d", call), "repo_analyzer", `{"task":"概述项目"}`)
		}
		if len(tools) == 0 {
			return schema.AssistantMessage(report, nil)
		}
		return toolCallMessage(fmt.Sprintf("call-%d", call), "project_scan", `{"path":"."}`)
	}}
	handler, _ := newSubAgentRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"分析项目"}`).Body.String())
	got, _ := answerAndDone(t, events)
	if got != report {
		t.Fatalf("answer = %q, want the sub-agent report", got)
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 21 {
		t.Fatalf("model calls = %d, want 21 (main once, repo_analyzer 20): %+v", len(toolSets), toolSets)
	}
	if !slices.Contains(toolSets[0], "repo_analyzer") {
		t.Fatalf("main call tools missing repo_analyzer: %v", toolSets[0])
	}
	for index := 1; index < 20; index++ {
		assertReadOnlyToolSet(t, toolSets[index], index)
	}
	if len(toolSets[20]) != 0 {
		t.Fatalf("repo_analyzer still exposes tools on its last call: %v", toolSets[20])
	}
	if !inputHasSystemMessage(fake.allInputs()[20], "直接回答") {
		t.Fatalf("repo_analyzer last input missing direct-answer system message")
	}
}

func TestForceAnswerHardLimitAllowsConfiguredPlusOneModelCalls(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n")
	fake := &adaptiveModel{reply: func(call int, tools []string) *schema.Message {
		return toolCallMessage(fmt.Sprintf("call-%d", call), "project_scan", `{"path":"."}`)
	}}
	handler, _ := newToolRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"一直调用工具"}`).Body.String())
	failure := errorEvent(t, events)
	if failure.Code != http.StatusInternalServerError {
		t.Fatalf("error event = %+v, want 500", failure)
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 5 {
		t.Fatalf("model calls = %d, want configured+1 = 5 before the hard limit errors: %+v", len(toolSets), toolSets)
	}
	for index := 0; index < 3; index++ {
		if len(toolSets[index]) == 0 {
			t.Fatalf("model call %d lost its tools before the limit: %+v", index, toolSets)
		}
	}
	for index := 3; index < 5; index++ {
		if len(toolSets[index]) != 0 {
			t.Fatalf("model call %d still exposes tools: %v", index, toolSets[index])
		}
	}
}

func TestForceAnswerResumeRestartsIterationCounter(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "marker.txt")
	if err := os.WriteFile(marker, []byte("delete me"), 0o644); err != nil {
		t.Fatal(err)
	}
	const answer = "已基于已有信息完成收尾。"
	fake := &adaptiveModel{reply: func(call int, tools []string) *schema.Message {
		if call == 1 {
			return toolCallMessage("call-rm", "terminal_exec", `{"command":"rm -rf marker.txt"}`)
		}
		if len(tools) == 0 {
			return schema.AssistantMessage(answer, nil)
		}
		return toolCallMessage(fmt.Sprintf("call-%d", call), "project_scan", `{"path":"."}`)
	}}
	handler, _ := newApprovalRouter(t, fake, root)

	events := parseSSE(t, postStream(t, handler, `{"content":"删除后继续分析"}`).Body.String())
	interrupt := interruptEvent(t, events)
	sessionID := sessionIDFromEvents(t, events)

	resumed := parseSSE(t, postResume(t, handler, sessionID, interrupt.ApprovalID, "approve", "").Body.String())
	got, _ := answerAndDone(t, resumed)
	if got != answer {
		t.Fatalf("answer = %q, want %q", got, answer)
	}

	toolSets := fake.toolNames()
	if len(toolSets) != 5 {
		t.Fatalf("model calls = %d, want 5 (counter restarts after resume): %+v", len(toolSets), toolSets)
	}
	for index := 0; index < 4; index++ {
		if len(toolSets[index]) == 0 {
			t.Fatalf("model call %d lost its tools before the limit: %+v", index, toolSets)
		}
	}
	if len(toolSets[4]) != 0 {
		t.Fatalf("resumed run still exposes tools on the last call: %v", toolSets[4])
	}
	if !inputHasSystemMessage(fake.allInputs()[4], "直接回答") {
		t.Fatalf("resumed run missing direct-answer system message")
	}
}
