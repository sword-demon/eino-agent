package httpx_test

import (
	"context"
	"net/http"
	"path/filepath"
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
	"eino-agent/internal/rag"
	"eino-agent/internal/store"
	workspacetool "eino-agent/internal/tool"
)

// newKnowledgeSearchRouter is newSubAgentRouter with a BM25-backed
// knowledge_search tool added to the sub-agents — the production wiring
// minus the embedding path.
func newKnowledgeSearchRouter(t *testing.T, chatModel model.BaseModel[*schema.Message], root string) (http.Handler, *store.Store) {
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

	bm25 := rag.NewBM25Index()
	bm25.Add("internal/app/main.go:1-10", "package app\n\nerror handling wraps errors with fmt.Errorf retry")
	retriever, err := rag.NewRetriever(rag.RetrieverOptions{
		BM25:   bm25,
		Vector: rag.NewVectorIndex(),
		Chunks: map[string]rag.IndexedChunk{
			"internal/app/main.go:1-10": {Path: "internal/app/main.go", StartLine: 1, EndLine: 10, Content: "error handling wraps errors with fmt.Errorf"},
		},
		ChunkCount: 1, IndexedFiles: 1,
	})
	if err != nil {
		t.Fatalf("build retriever: %v", err)
	}
	knowledgeSearch, err := workspacetool.NewKnowledgeSearchTool(retriever)
	if err != nil {
		t.Fatalf("build knowledge_search: %v", err)
	}
	subTools := append(tools, knowledgeSearch)

	assistant, err := agent.NewWithSubAgents(context.Background(), chatModel, "You are a test assistant.", 4, tools,
		agent.SubAgent{
			Name:          "repo_analyzer",
			Description:   "分析工作区仓库并输出结构化报告",
			Instruction:   agent.RepoAnalyzerInstruction,
			MaxIterations: 20,
			Tools:         subTools,
		},
		agent.SubAgent{
			Name:          "project_qa",
			Description:   "基于仓库代码回答具体模块、函数或流程的追问",
			Instruction:   agent.ProjectQAInstruction,
			MaxIterations: 10,
			Tools:         subTools,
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

func TestProjectQACanCallKnowledgeSearch(t *testing.T) {
	root := canonicalPath(t, t.TempDir())
	writeWorkspaceFile(t, root, "internal/app/main.go", "package app\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n")
	fake := &scriptedModel{steps: []*schema.Message{
		toolCallMessage("call-qa", "project_qa", `{"request":"怎么处理错误？"}`),
		toolCallMessage("call-knowledge", "knowledge_search", `{"query":"error handling"}`),
		schema.AssistantMessage("错误处理模式见 internal/app/main.go:3。", nil),
	}}
	handler, _ := newKnowledgeSearchRouter(t, fake, root)

	rec := postStream(t, handler, `{"content":"怎么处理错误？"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d", rec.Code)
	}
	events := parseSSE(t, rec.Body.String())

	sawKnowledgeCall, sawKnowledgeResult := false, false
	for _, event := range events {
		if event.Name != "knowledge_search" {
			continue
		}
		switch event.Type {
		case "tool_call":
			sawKnowledgeCall = true
			if !strings.Contains(event.Arguments, "query") {
				t.Fatalf("knowledge_search call missing query arg: %+v", event)
			}
		case "tool_result":
			sawKnowledgeResult = true
			if !strings.Contains(event.Result, `"path"`) {
				t.Fatalf("knowledge_search result missing path field: %+v", event)
			}
		}
	}
	if !sawKnowledgeCall || !sawKnowledgeResult {
		t.Fatalf("knowledge_search not observed: call=%v result=%v (events=%+v)", sawKnowledgeCall, sawKnowledgeResult, events)
	}
	foundToolResult := false
	for _, input := range fake.allInputs() {
		for _, message := range input {
			if message.Role == schema.Tool && message.ToolName == "knowledge_search" {
				foundToolResult = true
			}
		}
	}
	if !foundToolResult {
		t.Fatal("model never received the knowledge_search tool result")
	}
}

func TestProjectQAInstructionMentionsKnowledgeSearch(t *testing.T) {
	// Lightweight keyword assertions on the prompt contract (ticket 05).
	for _, keyword := range []string{"knowledge_search", "project_search", "相对路径:行号", "回退"} {
		if !strings.Contains(agent.ProjectQAInstruction, keyword) {
			t.Fatalf("ProjectQAInstruction missing %q", keyword)
		}
	}
}
