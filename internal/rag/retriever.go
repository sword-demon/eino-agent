package rag

import (
	"context"
	"errors"
	"log/slog"

	einoEmbedding "github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/components/retriever"
	"github.com/cloudwego/eino/schema"
)

// defaultTopK matches the knowledge_search tool default agreed in the spec.
const defaultTopK = 6

// IndexedChunk mirrors one stored chunk row the retriever reads content
// from after fusion. Defined here rather than importing the store package:
// the rag package must not depend on persistence (built with plain data).
type IndexedChunk struct {
	Path      string
	StartLine int
	EndLine   int
	Content   string
	Vector    []float64
}

// rrfK is the Reciprocal Rank Fusion constant: bigger values soften the
// advantage of being ranked first. 60 is the standard choice from the RRF
// paper and the one the spec fixed (D4).
const rrfK = 60

// Fused is one chunk after RRF fusion: the chunk ID plus its fused score.
type Fused struct {
	ID    string
	Score float64
}

// fuseRRF merges the BM25 and vector rankings with Reciprocal Rank Fusion:
// each list contributes 1/(k + rank) per doc. A doc hit by both lists sums
// both contributions, so dual hits outrank single hits — that is the point
// of fusion. Scores within one list are ignored; only the order counts.
func fuseRRF(bm25 []RankedDoc, vec []RankedChunk, k int, topK int) []Fused {
	scores := make(map[string]float64)
	addBM25 := func(list []RankedDoc) {
		for rank, doc := range list {
			scores[doc.ID] += 1 / float64(k+rank+1)
		}
	}
	addVec := func(list []RankedChunk) {
		for rank, doc := range list {
			scores[doc.ID] += 1 / float64(k+rank+1)
		}
	}
	addBM25(bm25)
	addVec(vec)

	fused := make([]Fused, 0, len(scores))
	for id, score := range scores {
		fused = append(fused, Fused{ID: id, Score: score})
	}
	return topKCapped(fused, topK)
}

func (f Fused) getID() string     { return f.ID }
func (f Fused) getScore() float64 { return f.Score }

// RetrieverOptions carries the retriever's collaborators. BM25 is required;
// Vector and Embedder are optional — without them retrieval degrades to pure
// BM25 (spec D7), without erroring. Chunks maps chunk ID to its stored body
// (the retriever looks content up after fusion); ChunkCount and
// IndexedFiles feed Status.
type RetrieverOptions struct {
	BM25         *BM25Index
	Vector       *VectorIndex
	Embedder     einoEmbedding.Embedder
	EmbedModel   string // model name reported in Status; empty when no embedder
	Chunks       map[string]IndexedChunk
	ChunkCount   int
	IndexedFiles int
	Logger       *slog.Logger
}

// errBM25Required is returned when a retriever is built without a BM25 index.
var errBM25Required = errors.New("rag retriever requires a bm25 index")

// Retriever fuses in-process BM25 and cosine vector search into one Eino
// retriever over stored chunks. It never returns an error for retrieval
// failures: callers (the knowledge_search tool) get empty results plus a
// Warn log instead (spec D7 — retrieval failure must not break Q&A).
type Retriever struct {
	bm25         *BM25Index
	vector       *VectorIndex
	embedder     einoEmbedding.Embedder
	model        string
	chunks       map[string]IndexedChunk
	chunkCount   int
	indexedFiles int
	logger       *slog.Logger
}

var _ retriever.Retriever = (*Retriever)(nil)

// NewRetriever assembles the hybrid retriever. BM25Index is mandatory —
// without it there is no retrieval at all.
func NewRetriever(opts RetrieverOptions) (*Retriever, error) {
	if opts.BM25 == nil {
		return nil, errBM25Required
	}
	return &Retriever{
		bm25:         opts.BM25,
		vector:       opts.Vector,
		embedder:     opts.Embedder,
		model:        opts.EmbedModel,
		chunks:       opts.Chunks,
		chunkCount:   opts.ChunkCount,
		indexedFiles: opts.IndexedFiles,
		logger:       opts.Logger,
	}, nil
}

// Retrieve implements the Eino retriever interface. topK comes from the
// caller options (default 6). The returned documents carry path/line/score/
// source metadata so answers can cite real file locations.
func (r *Retriever) Retrieve(ctx context.Context, query string, opts ...retriever.Option) ([]*schema.Document, error) {
	fallbackTopK := defaultTopK
	options := retriever.GetCommonOptions(&retriever.Options{TopK: &fallbackTopK}, opts...)
	topK := defaultTopK
	if options.TopK != nil {
		topK = *options.TopK
	}
	if topK <= 0 {
		return nil, nil
	}

	bm25Hits := r.bm25.Search(query, topK)
	if len(bm25Hits) == 0 && r.embedder == nil {
		return nil, nil
	}

	var vecHits []RankedChunk
	if r.embedder != nil {
		vecHits = r.vectorHits(ctx, query, topK)
	}

	fused := fuseRRF(bm25Hits, vecHits, rrfK, topK)
	if len(fused) == 0 {
		return nil, nil
	}

	docs := make([]*schema.Document, 0, len(fused))
	vecIDs := make(map[string]int, len(vecHits))
	for rank, hit := range vecHits {
		vecIDs[hit.ID] = rank
	}
	bm25IDs := make(map[string]int, len(bm25Hits))
	for rank, hit := range bm25Hits {
		bm25IDs[hit.ID] = rank
	}
	for _, f := range fused {
		chunk, ok := r.chunks[f.ID]
		if !ok {
			continue
		}
		source := "fused"
		_, inBM25 := bm25IDs[f.ID]
		_, inVec := vecIDs[f.ID]
		switch {
		case inBM25 && inVec:
			source = "fused"
		case inVec:
			source = "vector"
		default:
			source = "bm25"
		}
		docs = append(docs, &schema.Document{
			Content: chunk.Content,
			MetaData: map[string]any{
				"path":       chunk.Path,
				"start_line": chunk.StartLine,
				"end_line":   chunk.EndLine,
				"score":      f.Score,
				"source":     source,
			},
		})
	}
	return docs, nil
}

// vectorHits embeds the query and runs cosine search. Any failure — embedder
// error, dimension mismatch, empty index — degrades to nil hits with a Warn;
// the BM25 path still runs (spec D7).
func (r *Retriever) vectorHits(ctx context.Context, query string, topK int) []RankedChunk {
	vectors, err := r.embedder.EmbedStrings(ctx, []string{query})
	if err != nil {
		r.warn("rag query embedding failed; falling back to bm25", "error", err)
		return nil
	}
	if len(vectors) == 0 {
		return nil
	}
	if dims := r.vector.Dimensions(); dims > 0 && len(vectors[0]) != dims {
		r.warn("rag vector dimension mismatch; rebuild the index", "query_dim", len(vectors[0]), "index_dim", dims)
		return nil
	}
	return r.vector.Search(vectors[0], topK)
}

func (r *Retriever) warn(msg string, args ...any) {
	if r.logger != nil {
		r.logger.Warn(msg, args...)
	}
}

// IndexStatus is the snapshot served by GET /api/rag/status.
type IndexStatus struct {
	IndexedFiles  int
	Chunks        int
	HasEmbedding  bool
	Model         string
	Dimensions    int
	LastIndexedAt string // RFC3339; empty when never indexed
}

// Status reports the current index shape. Fields come from the in-memory
// state the indexing pipeline keeps; the retriever reads them for the status
// endpoint.
func (r *Retriever) Status() IndexStatus {
	return IndexStatus{
		IndexedFiles: r.indexedFiles,
		Chunks:       r.chunkCount,
		HasEmbedding: r.embedder != nil,
		Model:        r.model,
		Dimensions:   r.vectorDimensions(),
	}
}

func (r *Retriever) vectorDimensions() int {
	if r.vector == nil {
		return 0
	}
	return r.vector.Dimensions()
}
