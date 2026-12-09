package tool

import (
	"context"

	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/schema"
)

// KnowledgeRetriever is the retrieval capability knowledge_search needs. The
// narrow interface keeps the tool package free of the rag package.
type KnowledgeRetriever interface {
	Retrieve(ctx context.Context, query string, opts ...retriever.Option) ([]*schema.Document, error)
}

const (
	defaultKnowledgeTopK = 6
	maxKnowledgeTopK     = 20
)

// knowledgeSearchArgs is the tool's declared input schema.
type knowledgeSearchArgs struct {
	Query string `json:"query" jsonschema:"description=要语义检索的自然语言问题或关键词，必填"`
	TopK  int    `json:"top_k,omitempty" jsonschema:"description=最多返回的片段数，默认 6，最大 20"`
}

// knowledgeSnippet is one retrieved chunk in the tool's output shape.
type knowledgeSnippet struct {
	Path      string  `json:"path"`
	StartLine int     `json:"start_line"`
	EndLine   int     `json:"end_line"`
	Score     float64 `json:"score"`
	Source    string  `json:"source"`
	Content   string  `json:"content"`
}

// knowledgeSearchResult is the tool's whole output. Note carries the degrade
// explanation when retrieval found nothing or failed, so the model knows to
// fall back to project_search instead of assuming the workspace is empty.
type knowledgeSearchResult struct {
	Results []knowledgeSnippet `json:"results"`
	Note    string             `json:"note,omitempty"`
	Code    int                `json:"code,omitempty"`
	Error   string             `json:"error,omitempty"`
}

// NewKnowledgeSearchTool builds the knowledge_search tool over a retriever
// (D6: retrieval enters the agents as a tool, not a graph node). Retrieval
// failures degrade to empty results with an explanatory note — the tool never
// errors the agent run (spec D7).
func NewKnowledgeSearchTool(retr KnowledgeRetriever) (tool.InvokableTool, error) {
	invokable, err := utils.InferTool(
		"knowledge_search",
		"按语义检索工作区代码与文档，返回带路径与行号的相关片段；比 project_search 更适合自然语言问题，精确符号定位仍用 project_search。",
		func(ctx context.Context, args knowledgeSearchArgs) (knowledgeSearchResult, error) {
			return runKnowledgeSearch(ctx, retr, args)
		},
	)
	if err != nil {
		return nil, err
	}
	return observed{InvokableTool: invokable, name: "knowledge_search"}, nil
}

func runKnowledgeSearch(ctx context.Context, retr KnowledgeRetriever, args knowledgeSearchArgs) (knowledgeSearchResult, error) {
	if isBlank(args.Query) {
		return knowledgeSearchResult{Code: 400, Error: "query is required"}, nil
	}
	topK := args.TopK
	if topK <= 0 {
		topK = defaultKnowledgeTopK
	}
	if topK > maxKnowledgeTopK {
		topK = maxKnowledgeTopK
	}

	docs, err := retr.Retrieve(ctx, args.Query, retriever.WithTopK(topK))
	if err != nil {
		// D7: retrieval failure degrades to empty + note, never a tool error.
		return knowledgeSearchResult{
			Results: []knowledgeSnippet{},
			Note:    "检索暂时不可用（" + err.Error() + "）；可改用 project_search 做字面量定位。",
		}, nil
	}
	if len(docs) == 0 {
		return knowledgeSearchResult{
			Results: []knowledgeSnippet{},
			Note:    "语义检索无结果；可改用 project_search 做字面量定位，或确认工作区已建立索引。",
		}, nil
	}

	results := make([]knowledgeSnippet, 0, len(docs))
	for _, doc := range docs {
		snippet := knowledgeSnippet{Content: doc.Content}
		if doc.MetaData != nil {
			snippet.Path, _ = doc.MetaData["path"].(string)
			snippet.Source, _ = doc.MetaData["source"].(string)
			if v, ok := doc.MetaData["start_line"].(int); ok {
				snippet.StartLine = v
			}
			if v, ok := doc.MetaData["end_line"].(int); ok {
				snippet.EndLine = v
			}
			if v, ok := doc.MetaData["score"].(float64); ok {
				snippet.Score = v
			}
		}
		results = append(results, snippet)
	}
	return knowledgeSearchResult{Results: results}, nil
}

func isBlank(s string) bool {
	for _, r := range s {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
	}
	return true
}
