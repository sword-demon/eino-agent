package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/schema"
)

// fakeRAGRetriever drives the knowledge_search tool without a real index.
type fakeRAGRetriever struct {
	docs []*schema.Document
	err  error
}

func (f *fakeRAGRetriever) Retrieve(ctx context.Context, query string, opts ...retriever.Option) ([]*schema.Document, error) {
	return f.docs, f.err
}

func TestKnowledgeSearchReturnsSnippets(t *testing.T) {
	tool, err := NewKnowledgeSearchTool(&fakeRAGRetriever{docs: []*schema.Document{
		{Content: "error handling wraps errors", MetaData: map[string]any{
			"path": "internal/app/main.go", "start_line": 10, "end_line": 40,
			"score": 0.05, "source": "fused",
		}},
	}})

	raw, err := tool.InvokableRun(context.Background(), `{"query":"error handling"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	var result struct {
		Results []struct {
			Path      string  `json:"path"`
			StartLine int     `json:"start_line"`
			EndLine   int     `json:"end_line"`
			Score     float64 `json:"score"`
			Source    string  `json:"source"`
			Content   string  `json:"content"`
		} `json:"results"`
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results = %d, want 1 (%s)", len(result.Results), raw)
	}
	got := result.Results[0]
	if got.Path != "internal/app/main.go" || got.StartLine != 10 || got.EndLine != 40 {
		t.Fatalf("snippet = %+v", got)
	}
	if got.Source != "fused" || got.Score <= 0 {
		t.Fatalf("source/score = %s/%v", got.Source, got.Score)
	}
	if got.Content == "" {
		t.Fatal("content empty")
	}
	if result.Note != "" {
		t.Fatalf("note = %q, want empty on success", result.Note)
	}
}

func TestKnowledgeSearchValidation(t *testing.T) {
	tool, err := NewKnowledgeSearchTool(&fakeRAGRetriever{})
	if err != nil {
		t.Fatalf("NewKnowledgeSearchTool: %v", err)
	}
	cases := []struct {
		name string
		args string
	}{
		{"empty query", `{"query":"  "}`},
		{"missing query", `{}`},
	}
	for _, tc := range cases {
		raw, runErr := tool.InvokableRun(context.Background(), tc.args)
		if runErr != nil {
			t.Fatalf("%s: %v", tc.name, runErr)
		}
		if !strings.Contains(raw, `"code":400`) {
			t.Fatalf("%s: body = %s, want 400 code", tc.name, raw)
		}
	}
	// Malformed JSON is rejected by the Eino framework layer before the tool
	// function runs; the observed wrapper surfaces it as a 500 envelope.
	raw, runErr := tool.InvokableRun(context.Background(), `not-json`)
	if runErr != nil {
		t.Fatalf("bad json: unexpected error %v", runErr)
	}
	if !strings.Contains(raw, `"code":500`) {
		t.Fatalf("bad json body = %s, want 500 envelope", raw)
	}
}

func TestKnowledgeSearchEmptyResultsDegradeNote(t *testing.T) {
	tool, err := NewKnowledgeSearchTool(&fakeRAGRetriever{docs: nil})
	if err != nil {
		t.Fatalf("NewKnowledgeSearchTool: %v", err)
	}
	raw, err := tool.InvokableRun(context.Background(), `{"query":"anything"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(raw, `"results":[]`) {
		t.Fatalf("body = %s, want empty results", raw)
	}
	if !strings.Contains(raw, "note") || !strings.Contains(raw, "project_search") {
		t.Fatalf("body = %s, want degrade note mentioning project_search", raw)
	}
}

func TestKnowledgeSearchRetrieverFailureDegrades(t *testing.T) {
	tool, err := NewKnowledgeSearchTool(&fakeRAGRetriever{err: context.DeadlineExceeded})
	if err != nil {
		t.Fatalf("NewKnowledgeSearchTool: %v", err)
	}
	raw, err := tool.InvokableRun(context.Background(), `{"query":"anything"}`)
	if err != nil {
		t.Fatalf("retrieval failure must not error the tool: %v", err)
	}
	if !strings.Contains(raw, `"results":[]`) || !strings.Contains(raw, "note") {
		t.Fatalf("body = %s, want degraded empty results with note", raw)
	}
}

func TestKnowledgeSearchTopKClamped(t *testing.T) {
	var captured int
	retr := &countingRetriever{count: &captured}
	tool, err := NewKnowledgeSearchTool(retr)
	if err != nil {
		t.Fatalf("NewKnowledgeSearchTool: %v", err)
	}

	// The tool's job is to pass a sane topK to the retriever; the fake
	// returns everything, so the clamp is asserted on the captured value.
	if _, err := tool.InvokableRun(context.Background(), `{"query":"x","top_k":0}`); err != nil {
		t.Fatalf("run: %v", err)
	}
	if captured != defaultKnowledgeTopK {
		t.Fatalf("top_k 0 → %d, want default %d", captured, defaultKnowledgeTopK)
	}

	if _, err := tool.InvokableRun(context.Background(), `{"query":"x","top_k":50}`); err != nil {
		t.Fatalf("run: %v", err)
	}
	if captured > maxKnowledgeTopK {
		t.Fatalf("top_k 50 → %d, want clamped to %d", captured, maxKnowledgeTopK)
	}
}

// countingRetriever records the topK the tool asked for.
type countingRetriever struct {
	count *int
	docs  []*schema.Document
}

func (c *countingRetriever) Retrieve(ctx context.Context, query string, opts ...retriever.Option) ([]*schema.Document, error) {
	options := retriever.GetCommonOptions(&retriever.Options{}, opts...)
	if options.TopK != nil {
		*c.count = *options.TopK
	}
	return c.docs, nil
}
