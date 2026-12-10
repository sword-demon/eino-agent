package rag

// Property tests: invariants that must hold for arbitrary inputs.
// No external dependencies — uses hand-written random loops.

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// ---- helpers ----------------------------------------------------------------

func makeWord(rng *rand.Rand, n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[rng.Intn(len(letters))]
	}
	return string(b)
}

// randomDoc builds a string of nWords random lowercase words.
func randomDoc(rng *rand.Rand, nWords int) string {
	words := make([]string, nWords)
	for i := range words {
		words[i] = makeWord(rng, 1+rng.Intn(8))
	}
	return strings.Join(words, " ")
}

// computeExpectedAvgLen recomputes avgLen by walking docLen directly.
func computeExpectedAvgLen(idx *BM25Index) float64 {
	if len(idx.docLen) == 0 {
		return 0
	}
	total := 0
	for _, l := range idx.docLen {
		total += l
	}
	return float64(total) / float64(len(idx.docLen))
}

// ---- BM25 invariants ---------------------------------------------------------

// TestBM25AvgLenInvariant: after any sequence of Add/Remove,
// avgLen == sum(docLen)/N at every step.
func TestBM25AvgLenInvariant(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	const iters = 100

	for iter := 0; iter < iters; iter++ {
		idx := NewBM25Index()
		nDocs := 2 + rng.Intn(30)
		ids := make([]string, nDocs)
		for i := range ids {
			ids[i] = fmt.Sprintf("d%d", i)
		}

		// Mix of adds, re-adds, and removes.
		for step := 0; step < 50; step++ {
			id := ids[rng.Intn(len(ids))]
			op := rng.Intn(3)
			switch op {
			case 0, 1:
				idx.Add(id, randomDoc(rng, 1+rng.Intn(20)))
			case 2:
				idx.Remove(id)
			}

			got := idx.avgLen
			want := computeExpectedAvgLen(idx)
			if math.Abs(got-want) > 1e-9 {
				t.Fatalf("iter %d step %d: avgLen = %v, want %v", iter, step, got, want)
			}
		}
	}
}

// TestBM25RemoveEquivalence: Remove(id) leaves the index producing the same
// Search results as an index that never contained that id.
func TestBM25RemoveEquivalence(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	const iters = 100

	for iter := 0; iter < iters; iter++ {
		nDocs := 3 + rng.Intn(15)
		query := randomDoc(rng, 1+rng.Intn(4))

		// Build "without" index — never add the target doc.
		without := NewBM25Index()
		// Build "with then remove" index.
		withRemove := NewBM25Index()

		targetID := fmt.Sprintf("target-%d", iter)
		targetDoc := randomDoc(rng, 2+rng.Intn(10))

		for i := 0; i < nDocs; i++ {
			id := fmt.Sprintf("doc-%d-%d", iter, i)
			text := randomDoc(rng, 2+rng.Intn(15))
			without.Add(id, text)
			withRemove.Add(id, text)
		}
		// Add target only to withRemove, then remove it.
		withRemove.Add(targetID, targetDoc)
		withRemove.Remove(targetID)

		// avgLen must match.
		wantAvg := computeExpectedAvgLen(without)
		gotAvg := withRemove.avgLen
		if math.Abs(gotAvg-wantAvg) > 1e-9 {
			t.Fatalf("iter %d: avgLen after remove = %v, without = %v", iter, gotAvg, wantAvg)
		}

		// Search results must match (top-5).
		wantRes := without.Search(query, 5)
		gotRes := withRemove.Search(query, 5)
		if len(wantRes) != len(gotRes) {
			t.Fatalf("iter %d: result count %d vs %d", iter, len(gotRes), len(wantRes))
		}
		for i, w := range wantRes {
			g := gotRes[i]
			if w.ID != g.ID {
				t.Fatalf("iter %d: result[%d] id %q vs %q", iter, i, g.ID, w.ID)
			}
			if math.Abs(g.Score-w.Score) > 1e-9 {
				t.Fatalf("iter %d: result[%d] score %v vs %v", iter, i, g.Score, w.Score)
			}
		}
	}
}

// ---- topKCapped invariants --------------------------------------------------

// TestTopKCappedInvariants: output length ≤ min(k, len(input)), scores are
// descending, and the ids returned are the actual highest-scored ones.
func TestTopKCappedInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const iters = 200

	for iter := 0; iter < iters; iter++ {
		n := rng.Intn(30)
		k := 1 + rng.Intn(10)

		items := make([]RankedDoc, n)
		for i := range items {
			items[i] = RankedDoc{
				ID:    fmt.Sprintf("d%d", i),
				Score: rng.Float64()*100 - 50,
			}
		}

		result := topKCapped(items, k)

		// Length invariant.
		maxLen := min(k, n)
		if len(result) > maxLen {
			t.Fatalf("iter %d: len=%d, want ≤ %d", iter, len(result), maxLen)
		}

		// Descending order invariant.
		for i := 1; i < len(result); i++ {
			if result[i].Score > result[i-1].Score {
				t.Fatalf("iter %d: out of order at [%d] score=%v > [%d] score=%v",
					iter, i, result[i].Score, i-1, result[i-1].Score)
			}
		}

		// Content correctness: result IDs must be the top-k by score.
		sorted := make([]RankedDoc, len(items))
		copy(sorted, items)
		sort.Slice(sorted, func(a, b int) bool { return sorted[a].Score > sorted[b].Score })
		expectedTopK := sorted
		if len(expectedTopK) > k {
			expectedTopK = expectedTopK[:k]
		}

		// Build sets and compare (order already checked above).
		gotSet := make(map[string]float64, len(result))
		for _, r := range result {
			gotSet[r.ID] = r.Score
		}
		for _, w := range expectedTopK {
			sc, ok := gotSet[w.ID]
			if !ok {
				t.Fatalf("iter %d: expected id %q missing from result", iter, w.ID)
			}
			if math.Abs(sc-w.Score) > 1e-12 {
				t.Fatalf("iter %d: id %q score %v, want %v", iter, w.ID, sc, w.Score)
			}
		}
	}
}

// ---- ChunkLines invariants --------------------------------------------------

// TestChunkLinesInvariants: chunk count ≥ 0, StartLine strictly increases,
// adjacent chunk step = window-overlap = 50, same input produces same Hash.
func TestChunkLinesInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	const step = chunkWindowLines - chunkOverlapLines // 50

	for iter := 0; iter < 200; iter++ {
		nLines := rng.Intn(200)
		lines := make([]string, nLines)
		for i := range lines {
			if rng.Intn(10) == 0 {
				lines[i] = ""
			} else {
				lines[i] = makeWord(rng, 1+rng.Intn(20))
			}
		}
		content := strings.Join(lines, "\n")

		chunks := ChunkLines("file.go", content)

		// StartLine strictly increases.
		for i := 1; i < len(chunks); i++ {
			if chunks[i].StartLine <= chunks[i-1].StartLine {
				t.Fatalf("iter %d: StartLine not strictly increasing at [%d]: %d <= %d",
					iter, i, chunks[i].StartLine, chunks[i-1].StartLine)
			}
		}

		// Adjacent step is exactly `step` (or last window truncation).
		for i := 1; i < len(chunks); i++ {
			diff := chunks[i].StartLine - chunks[i-1].StartLine
			if diff != step {
				// OK only if the previous chunk's end was the last line.
				if chunks[i-1].EndLine < chunks[i].StartLine+step-1 {
					t.Fatalf("iter %d: unexpected step %d between chunk[%d] and [%d]",
						iter, diff, i-1, i)
				}
			}
		}

		// Hash stability: same input must yield same hashes.
		again := ChunkLines("file.go", content)
		if len(again) != len(chunks) {
			t.Fatalf("iter %d: second call produced %d chunks, want %d", iter, len(again), len(chunks))
		}
		for i, c := range chunks {
			if again[i].Hash != c.Hash {
				t.Fatalf("iter %d chunk[%d]: hash not stable", iter, i)
			}
		}
	}
}

// ---- VectorIndex cosine range -----------------------------------------------

// TestVectorIndexCosineRange: cosine scores are in [-1-ε, 1+ε].
func TestVectorIndexCosineRange(t *testing.T) {
	rng := rand.New(rand.NewSource(31))
	const eps = 1e-9

	for iter := 0; iter < 200; iter++ {
		dim := 1 + rng.Intn(16)
		n := 1 + rng.Intn(20)
		idx := NewVectorIndex()

		for i := 0; i < n; i++ {
			vec := make([]float64, dim)
			for j := range vec {
				vec[j] = rng.NormFloat64()
			}
			_ = idx.Add(fmt.Sprintf("v%d", i), vec)
		}

		query := make([]float64, dim)
		for j := range query {
			query[j] = rng.NormFloat64()
		}

		results := idx.Search(query, n)
		for _, r := range results {
			if r.Score < -1-eps || r.Score > 1+eps {
				t.Fatalf("iter %d: cosine score %v out of range [-1,1]", iter, r.Score)
			}
		}
	}
}

// ---- Benchmarks -------------------------------------------------------------

func buildBenchIndex(b *testing.B, n int) *BM25Index {
	b.Helper()
	rng := rand.New(rand.NewSource(0))
	idx := NewBM25Index()
	for i := 0; i < n; i++ {
		idx.Add(fmt.Sprintf("doc%d", i), randomDoc(rng, 10+rng.Intn(20)))
	}
	return idx
}

func BenchmarkBM25Add(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	idx := buildBenchIndex(b, 500)
	docs := make([]string, b.N)
	for i := range docs {
		docs[i] = randomDoc(rng, 10+rng.Intn(20))
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx.Add(fmt.Sprintf("bench%d", i), docs[i])
	}
}

func BenchmarkBM25Remove(b *testing.B) {
	const pool = 500
	rng := rand.New(rand.NewSource(2))
	idx := buildBenchIndex(b, pool)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		id := fmt.Sprintf("doc%d", i%pool)
		idx.Remove(id)
		// Re-add so the pool stays non-empty.
		idx.Add(id, randomDoc(rng, 10+rng.Intn(20)))
	}
}

func BenchmarkBM25Search(b *testing.B) {
	idx := buildBenchIndex(b, 500)
	query := "error handling returns nil pointer"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = idx.Search(query, 6)
	}
}
