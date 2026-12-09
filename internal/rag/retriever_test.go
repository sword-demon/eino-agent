package rag

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	einoEmbedding "github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/components/retriever"
)

// ---- fakes ----

type fakeEmbedder struct {
	vec    []float64
	err    error
	called int
}

func (f *fakeEmbedder) EmbedStrings(ctx context.Context, texts []string, opts ...einoEmbedding.Option) ([][]float64, error) {
	f.called++
	if f.err != nil {
		return nil, f.err
	}
	out := make([][]float64, len(texts))
	for i := range out {
		out[i] = f.vec
	}
	return out, nil
}

// ---- RRF fusion ----

func TestRRFFusionOrdersAndDedups(t *testing.T) {
	// bm25 order: a > b > c; vector order: b > d > a.
	bm25 := []RankedDoc{{ID: "a", Score: 10}, {ID: "b", Score: 5}, {ID: "c", Score: 1}}
	vec := []RankedChunk{{ID: "b", Score: 0.9}, {ID: "d", Score: 0.8}, {ID: "a", Score: 0.7}}

	got := fuseRRF(bm25, vec, 60, 4)
	// RRF: a = 1/1 + 1/3, b = 1/2 + 1/1, c = 1/3, d = 1/2 → b > a > d > c.
	if len(got) != 4 {
		t.Fatalf("len = %d, want 4", len(got))
	}
	if got[0].ID != "b" {
		t.Fatalf("first = %s, want b (1/2+1/1)", got[0].ID)
	}
	if got[1].ID != "a" {
		t.Fatalf("second = %s, want a (1/1+1/3)", got[1].ID)
	}
	if got[2].ID != "d" || got[3].ID != "c" {
		t.Fatalf("tail = [%s %s], want [d c]", got[2].ID, got[3].ID)
	}
}

func TestRRFFusionDedupKeepsBestRank(t *testing.T) {
	// Same doc in both lists: contribution from both, no duplicate ID.
	bm25 := []RankedDoc{{ID: "a", Score: 10}}
	vec := []RankedChunk{{ID: "a", Score: 0.9}}
	got := fuseRRF(bm25, vec, 60, 5)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1 (deduped)", len(got))
	}
	// a gets 1/1 + 1/1 = 2/61; a doc ranked only first in one list gets 1/61,
	// so a must beat it.
	other := fuseRRF([]RankedDoc{{ID: "a", Score: 10}}, []RankedChunk{{ID: "z", Score: 1}}, 60, 5)
	if got[0].Score <= other[0].Score {
		t.Fatalf("dual-hit score %v must beat single-hit %v", got[0].Score, other[0].Score)
	}
}

func TestRRFSingleSide(t *testing.T) {
	got := fuseRRF([]RankedDoc{{ID: "a", Score: 3}, {ID: "b", Score: 2}}, nil, 60, 5)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("bm25 only = %+v, want order [a b]", got)
	}
	got = fuseRRF(nil, []RankedChunk{{ID: "v", Score: 0.5}}, 60, 5)
	if len(got) != 1 || got[0].ID != "v" {
		t.Fatalf("vector only = %+v", got)
	}
}

// ---- retriever ----

func newTestRetriever(t *testing.T) *Retriever {
	t.Helper()
	bm25 := NewBM25Index()
	bm25.Add("kb/a.go:1-60", "error handling wraps errors with fmt.Errorf retry")
	bm25.Add("kb/b.go:1-30", "quota gate checks token limit daily reset")
	vec := NewVectorIndex()
	_ = vec.Add("kb/a.go:1-60", []float64{1, 0})
	_ = vec.Add("kb/b.go:1-30", []float64{0, 1})
	chunks := map[string]IndexedChunk{
		"kb/a.go:1-60": {Path: "kb/a.go", StartLine: 1, EndLine: 60, Content: "error handling wraps errors"},
		"kb/b.go:1-30": {Path: "kb/b.go", StartLine: 1, EndLine: 30, Content: "quota gate checks tokens"},
	}
	r, err := NewRetriever(RetrieverOptions{
		BM25:         bm25,
		Vector:       vec,
		Chunks:       chunks,
		ChunkCount:   2,
		IndexedFiles: 2,
	})
	if err != nil {
		t.Fatalf("NewRetriever: %v", err)
	}
	return r
}

func TestRetrieverImplementsEinoInterface(t *testing.T) {
	var _ retriever.Retriever = (*Retriever)(nil)
}

func TestRetrieverRequiresBM25(t *testing.T) {
	if _, err := NewRetriever(RetrieverOptions{}); err == nil {
		t.Fatal("nil bm25 index: want error")
	}
}

func TestRetrieverRejectsEmbedderWithoutVector(t *testing.T) {
	if _, err := NewRetriever(RetrieverOptions{BM25: NewBM25Index(), Embedder: &fakeEmbedder{}}); err == nil {
		t.Fatal("embedder without vector index: want error (would panic on retrieve)")
	}
}

func TestRetrieverDegradeLogsWarning(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	bm25 := NewBM25Index()
	bm25.Add("a.go:1-10", "error handling content")
	vec := NewVectorIndex()
	_ = vec.Add("a.go:1-10", []float64{1, 0})
	r, err := NewRetriever(RetrieverOptions{
		BM25: bm25, Vector: vec,
		Chunks: map[string]IndexedChunk{"a.go:1-10": {Path: "a.go", Content: "x"}},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("NewRetriever: %v", err)
	}
	r.embedder = &fakeEmbedder{err: errors.New("provider down")}

	docs, err := r.Retrieve(context.Background(), "error handling", retriever.WithTopK(5))
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(docs) == 0 {
		t.Fatal("expected bm25 fallback docs")
	}
	if !strings.Contains(buf.String(), "rag query embedding failed") {
		t.Fatalf("log = %q, want degrade warning", buf.String())
	}
}

func TestRetrieverHybridFusedSources(t *testing.T) {
	r := newTestRetriever(t)
	r.embedder = &fakeEmbedder{vec: []float64{1, 0}}

	docs, err := r.Retrieve(context.Background(), "error handling", retriever.WithTopK(5))
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(docs) == 0 {
		t.Fatal("no docs")
	}
	first := docs[0]
	if first.Content == "" {
		t.Fatal("empty content")
	}
	meta := first.MetaData
	if meta["path"] != "kb/a.go" {
		t.Fatalf("path = %v", meta["path"])
	}
	if meta["start_line"] != 1 || meta["end_line"] != 60 {
		t.Fatalf("lines = %v/%v", meta["start_line"], meta["end_line"])
	}
	if _, ok := meta["score"].(float64); !ok {
		t.Fatalf("score = %T, want float64", meta["score"])
	}
	if src, ok := meta["source"].(string); !ok || src == "" {
		t.Fatalf("source = %v", meta["source"])
	}
}

func TestRetrieverDegradesToBM25WithoutEmbedder(t *testing.T) {
	r := newTestRetriever(t)

	docs, err := r.Retrieve(context.Background(), "error handling", retriever.WithTopK(5))
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	for _, doc := range docs {
		if doc.MetaData["source"] != "bm25" {
			t.Fatalf("source = %v, want bm25", doc.MetaData["source"])
		}
	}
}

func TestRetrieverDegradesOnDimensionMismatch(t *testing.T) {
	r := newTestRetriever(t)
	// Embedder returns 4-dim vectors while the index holds 2-dim docs:
	// cosine finds nothing → results fall back to the BM25 path.
	r.embedder = &fakeEmbedder{vec: []float64{1, 0, 0, 0}}

	docs, err := r.Retrieve(context.Background(), "error handling", retriever.WithTopK(5))
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(docs) == 0 {
		t.Fatal("dimension mismatch must degrade to BM25, not empty")
	}
	for _, doc := range docs {
		if doc.MetaData["source"] != "bm25" {
			t.Fatalf("source = %v, want bm25 after degrade", doc.MetaData["source"])
		}
	}
}

func TestVectorSearchSkipsStaleDimensionDocs(t *testing.T) {
	// Stale-index detection at the vector-index level (02 评审记债): docs with
	// a dimension other than the query are skipped, not panicked on; the
	// caller detects staleness via Dimensions() vs the embedder's output.
	idx := NewVectorIndex()
	_ = idx.Add("fresh", []float64{1, 0})
	_ = idx.Add("stale", []float64{1, 0, 0, 0}) // old model, 4-dim

	ranked := idx.Search([]float64{1, 0}, 5)
	if len(ranked) != 1 || ranked[0].ID != "fresh" {
		t.Fatalf("ranked = %+v, want only fresh (stale skipped)", ranked)
	}
	// Dimensions() on a mixed-dimension index returns "some" stored dimension
	// (map order), so only assert it on a homogeneous index.
	homogeneous := NewVectorIndex()
	_ = homogeneous.Add("a", []float64{1, 0, 0})
	if homogeneous.Dimensions() != 3 {
		t.Fatalf("dimensions = %d, want 3", homogeneous.Dimensions())
	}
}

func TestRetrieverDegradesOnEmbedderFailure(t *testing.T) {
	r := newTestRetriever(t)
	r.embedder = &fakeEmbedder{err: errors.New("provider down")}

	docs, err := r.Retrieve(context.Background(), "error handling", retriever.WithTopK(5))
	if err != nil {
		t.Fatalf("embedder failure must not error out: %v", err)
	}
	if len(docs) == 0 {
		t.Fatal("expected BM25 fallback docs")
	}
	for _, doc := range docs {
		if doc.MetaData["source"] != "bm25" {
			t.Fatalf("source = %v, want bm25", doc.MetaData["source"])
		}
	}
}

func TestRetrieverEmptyQuery(t *testing.T) {
	r := newTestRetriever(t)
	docs, err := r.Retrieve(context.Background(), "   ")
	if err != nil {
		t.Fatalf("empty query: %v", err)
	}
	if len(docs) != 0 {
		t.Fatalf("empty query docs = %d, want 0", len(docs))
	}
}

func TestRetrieverTopKDefault(t *testing.T) {
	r := newTestRetriever(t)
	docs, err := r.Retrieve(context.Background(), "error")
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(docs) > defaultTopK {
		t.Fatalf("docs = %d, want <= default %d", len(docs), defaultTopK)
	}
}

// ---- index state machine ----

func TestRetrieverStatusFields(t *testing.T) {
	r := newTestRetriever(t)
	status := r.Status()
	if status.IndexedFiles != 2 {
		t.Fatalf("indexed_files = %d, want 2", status.IndexedFiles)
	}
	if status.Chunks != 2 {
		t.Fatalf("chunks = %d, want 2", status.Chunks)
	}
	if status.HasEmbedding {
		t.Fatal("has_embedding = true, want false (no embedder)")
	}
	if status.Dimensions != 2 {
		t.Fatalf("dimensions = %d, want 2", status.Dimensions)
	}
	if status.Model != "" {
		t.Fatalf("model = %q, want empty", status.Model)
	}
	if status.LastIndexedAt != "" {
		t.Fatalf("last_indexed_at = %q, want empty in fake store", status.LastIndexedAt)
	}
}

func TestRetrieverStatusLastIndexedAtInjected(t *testing.T) {
	bm25 := NewBM25Index()
	bm25.Add("a.go:1-10", "content")
	r, err := NewRetriever(RetrieverOptions{BM25: bm25, LastIndexedAt: "2026-12-09T10:00:00Z"})
	if err != nil {
		t.Fatalf("NewRetriever: %v", err)
	}
	if got := r.Status().LastIndexedAt; got != "2026-12-09T10:00:00Z" {
		t.Fatalf("last_indexed_at = %q, want injected value", got)
	}
}
