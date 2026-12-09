package rag

import (
	"context"
	"errors"
	"fmt"
	"math"

	einoOpenAI "github.com/cloudwego/eino-ext/components/embedding/openai"
	einoEmbedding "github.com/cloudwego/eino/components/embedding"
)

// VectorIndex is an in-memory brute-force cosine index. The scale is one
// repository's chunks (thousands), so a linear scan is milliseconds and an
// ANN structure would be premature.
type VectorIndex struct {
	vectors map[string][]float64
	norms   map[string]float64
}

// NewVectorIndex returns an empty index.
func NewVectorIndex() *VectorIndex {
	return &VectorIndex{
		vectors: make(map[string][]float64),
		norms:   make(map[string]float64),
	}
}

// Add stores one vector under id, replacing any previous one.
func (idx *VectorIndex) Add(id string, vec []float64) error {
	if len(vec) == 0 {
		return fmt.Errorf("vector %q: dimension must be positive", id)
	}
	idx.vectors[id] = vec
	idx.norms[id] = norm(vec)
	return nil
}

// Remove drops one vector. Unknown ids are a no-op.
func (idx *VectorIndex) Remove(id string) {
	delete(idx.vectors, id)
	delete(idx.norms, id)
}

// RankedChunk is one scored vector match; Score is the cosine similarity
// (-1..1, higher is closer).
type RankedChunk struct {
	ID    string
	Score float64
}

// Search scans every stored vector and returns the topK most similar by
// cosine. Vectors whose dimension differs from the query are skipped rather
// than erroring: a stale index (model switched, dimensions changed) then
// surfaces as "fewer hits", never a panic; callers detect it via the index
// status instead.
func (idx *VectorIndex) Search(query []float64, topK int) []RankedChunk {
	if topK <= 0 || len(query) == 0 || len(idx.vectors) == 0 {
		return nil
	}
	qnorm := norm(query)
	if qnorm == 0 {
		return nil
	}
	var ranked []RankedChunk
	for id, vec := range idx.vectors {
		if len(vec) != len(query) {
			continue
		}
		score := dot(query, vec) / (qnorm * idx.norms[id])
		if idx.norms[id] == 0 {
			continue
		}
		ranked = append(ranked, RankedChunk{ID: id, Score: score})
	}
	// Insertion sort descending, capped at topK — same shape as BM25Index.
	top := make([]RankedChunk, 0, min(topK, len(ranked)))
	for _, r := range ranked {
		pos := len(top)
		if pos == topK && top[pos-1].Score >= r.Score {
			continue
		}
		if pos < topK {
			top = append(top, r)
		} else {
			top[pos-1] = r
		}
		for i := len(top) - 1; i > 0 && top[i].Score > top[i-1].Score; i-- {
			top[i], top[i-1] = top[i-1], top[i]
		}
	}
	return top
}

// Dimensions reports the vector length the index currently holds, or 0 when
// empty. Callers use it to detect a stale index after the embedding model
// changed.
func (idx *VectorIndex) Dimensions() int {
	for _, vec := range idx.vectors {
		return len(vec)
	}
	return 0
}

func dot(a, b []float64) float64 {
	sum := 0.0
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

func norm(vec []float64) float64 {
	return math.Sqrt(dot(vec, vec))
}

// ErrEmbeddingCountMismatch means the server returned fewer vectors than
// inputs, which would silently misalign chunk-to-vector mapping.
var ErrEmbeddingCountMismatch = errors.New("embedding count mismatch")

// EmbedderOptions configures the OpenAI-compatible embedder.
type EmbedderOptions struct {
	BaseURL   string
	APIKey    string
	Model     string
	BatchSize int
	Timeout   int64 // seconds; 0 picks the client default
}

// Embedder wraps the eino-ext OpenAI embedder. It satisfies the Eino
// embedding.Embedder interface and adds batch splitting: the underlying
// client sends all texts in one request, which vendors cap.
type Embedder struct {
	inner     einoEmbedding.Embedder
	batchSize int
}

var _ einoEmbedding.Embedder = (*Embedder)(nil)

// NewOpenAIEmbedder builds an embedder for any OpenAI-compatible /embeddings
// endpoint. Options are validated here so misconfiguration fails fast.
func NewOpenAIEmbedder(ctx context.Context, opts EmbedderOptions) (*Embedder, error) {
	if opts.BaseURL == "" {
		return nil, errors.New("embedding base url is required")
	}
	if opts.APIKey == "" {
		return nil, errors.New("embedding api key is required")
	}
	if opts.Model == "" {
		return nil, errors.New("embedding model is required")
	}
	if opts.BatchSize <= 0 {
		return nil, errors.New("embedding batch size must be positive")
	}
	inner, err := einoOpenAI.NewEmbedder(ctx, &einoOpenAI.EmbeddingConfig{
		BaseURL: opts.BaseURL,
		APIKey:  opts.APIKey,
		Model:   opts.Model,
	})
	if err != nil {
		return nil, fmt.Errorf("build openai embedder: %w", err)
	}
	return &Embedder{inner: inner, batchSize: opts.BatchSize}, nil
}

// EmbedStrings embeds texts in batches, preserving input order. An empty
// input returns no vectors without touching the network.
func (e *Embedder) EmbedStrings(ctx context.Context, texts []string, opts ...einoEmbedding.Option) ([][]float64, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	vectors := make([][]float64, 0, len(texts))
	for start := 0; start < len(texts); start += e.batchSize {
		end := min(start+e.batchSize, len(texts))
		batch, err := e.inner.EmbedStrings(ctx, texts[start:end], opts...)
		if err != nil {
			return nil, fmt.Errorf("embedding batch [%d,%d): %w", start, end, err)
		}
		if len(batch) != end-start {
			return nil, fmt.Errorf("embedding batch [%d,%d): got %d vectors: %w",
				start, end, len(batch), ErrEmbeddingCountMismatch)
		}
		vectors = append(vectors, batch...)
	}
	return vectors, nil
}
