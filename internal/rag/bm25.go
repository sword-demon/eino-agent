package rag

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"unicode"
)

// maxChunkFileBytes is the ChunkLines fallback ceiling. The indexing
// pipeline passes the configured tool limit (SearchMaxFileBytes) through
// ChunkLinesWithLimit; this constant only guards direct callers.
const maxChunkFileBytes = 512 << 10

// chunkWindowLines and chunkOverlapLines shape one indexed chunk. 60 lines is
// small enough for focused retrieval and large enough to keep a function body
// together in most Go sources; 10 lines of overlap stop a symbol from being
// split exactly at a window border.
const (
	chunkWindowLines  = 60
	chunkOverlapLines = 10
)

// Chunk is one indexable slice of a file.
type Chunk struct {
	Path      string
	StartLine int // 1-based, inclusive
	EndLine   int // 1-based, inclusive
	Content   string
	Hash      string
}

// ChunkLines splits file content into overlapping line windows at the
// default byte ceiling. Binary content (any NUL byte) and files above the
// ceiling yield no chunks — the same rule the read/search tools apply.
// Empty or blank-only files also yield none: there is nothing worth
// retrieving.
func ChunkLines(path, content string) []Chunk {
	return ChunkLinesWithLimit(path, content, maxChunkFileBytes)
}

// ChunkLinesWithLimit is ChunkLines with a caller-supplied file-size ceiling,
// so the indexing pipeline enforces the same configured limit as the tools.
func ChunkLinesWithLimit(path, content string, maxFileBytes int64) []Chunk {
	if len(content) == 0 || int64(len(content)) > maxFileBytes {
		return nil
	}
	if strings.IndexByte(content, 0) >= 0 {
		return nil
	}
	lines := strings.Split(content, "\n")
	// Trim trailing empty lines so a blank-tailed file doesn't grow the last
	// window with nothing.
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}

	chunks := make([]Chunk, 0, len(lines)/chunkWindowLines+1)
	for start := 0; start < len(lines); start += chunkWindowLines - chunkOverlapLines {
		end := start + chunkWindowLines
		if end > len(lines) {
			end = len(lines)
		}
		window := lines[start:end]
		if allBlank(window) {
			// A fully blank window (possible when overlap lands between
			// blank runs) carries no evidence; skip but keep advancing.
			if end == len(lines) {
				break
			}
			continue
		}
		text := strings.Join(window, "\n")
		sum := sha256.Sum256([]byte(text))
		chunks = append(chunks, Chunk{
			Path:      path,
			StartLine: start + 1,
			EndLine:   end,
			Content:   text,
			Hash:      hex.EncodeToString(sum[:8]),
		})
		if end == len(lines) {
			break
		}
	}
	return chunks
}

func allBlank(lines []string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			return false
		}
	}
	return true
}

// Tokenize splits text into index terms. ASCII runs of letters and digits
// become lowercase words ("user_id" -> "user", "id": `_` separates, matching
// how identifiers read in queries); CJK runs become character bigrams, which
// is the cheapest useful approximation of Chinese word segmentation without
// pulling in a segmentation library. An empty result is valid (the doc/query
// then matches nothing).
func Tokenize(text string) []string {
	lower := strings.ToLower(text)
	var words []string
	var ascii strings.Builder
	var cjk []rune

	flushASCII := func() {
		if ascii.Len() > 0 {
			words = append(words, ascii.String())
			ascii.Reset()
		}
	}
	flushCJK := func() {
		for i := 0; i+1 < len(cjk); i++ {
			words = append(words, string([]rune{cjk[i], cjk[i+1]}))
		}
		// A single CJK char cannot form a bigram; index it alone so one-char
		// queries still match.
		if len(cjk) == 1 {
			words = append(words, string(cjk))
		}
		cjk = cjk[:0]
	}

	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			flushCJK()
			ascii.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjk = append(cjk, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return words
}

// RankedDoc is one scored document: an ID chosen by the caller plus the BM25
// score. Higher is better.
type RankedDoc struct {
	ID    string
	Score float64
}

// bm25K1 and bm25B are the standard Okapi parameters: k1 controls term
// frequency saturation, b the length normalization strength.
const (
	bm25K1 = 1.5
	bm25B  = 0.75
)

// BM25Index is an in-memory Okapi BM25 index over caller-assigned doc IDs.
// Not safe for concurrent mutation; build it once and search concurrently
// (search only reads).
type BM25Index struct {
	// termDocs maps each term to the docs containing it with their counts.
	termDocs map[string]map[string]int
	docLen   map[string]int
	// totalDocLen is the running sum of docLen, kept in sync by add and
	// remove so the average is O(1) per mutation instead of a full rescan.
	totalDocLen int
	avgLen      float64
}

// NewBM25Index returns an empty index.
func NewBM25Index() *BM25Index {
	return &BM25Index{
		termDocs: make(map[string]map[string]int),
		docLen:   make(map[string]int),
	}
}

// Add indexes one document under id. Re-adding an id replaces its previous
// contribution, so callers can rebuild one doc without recreating the index.
func (idx *BM25Index) Add(id, text string) {
	idx.removeDoc(id)
	tokens := Tokenize(text)
	idx.docLen[id] = len(tokens)
	idx.totalDocLen += len(tokens)

	counts := make(map[string]int, len(tokens))
	for _, token := range tokens {
		counts[token]++
	}
	for term, count := range counts {
		docs, ok := idx.termDocs[term]
		if !ok {
			docs = make(map[string]int)
			idx.termDocs[term] = docs
		}
		docs[id] = count
	}

	idx.updateAvgLen()
}

// Remove drops one document from the index.
func (idx *BM25Index) Remove(id string) {
	idx.removeDoc(id)
	idx.updateAvgLen()
}

// removeDoc removes id's postings and length contribution. Used as the shared
// inner step of Remove and the replace path in Add, ensuring a re-added id
// never counts its old length twice.
func (idx *BM25Index) removeDoc(id string) {
	length, ok := idx.docLen[id]
	if !ok {
		return
	}
	delete(idx.docLen, id)
	idx.totalDocLen -= length
	for term, docs := range idx.termDocs {
		delete(docs, id)
		if len(docs) == 0 {
			delete(idx.termDocs, term)
		}
	}
}

func (idx *BM25Index) updateAvgLen() {
	if len(idx.docLen) == 0 {
		idx.avgLen = 0
		return
	}
	idx.avgLen = float64(idx.totalDocLen) / float64(len(idx.docLen))
}

// Search scores every doc matching any query term and returns the topK
// highest-scoring docs in descending order. An empty query, unknown terms, or
// topK <= 0 return nil.
func (idx *BM25Index) Search(query string, topK int) []RankedDoc {
	if topK <= 0 {
		return nil
	}
	terms := Tokenize(query)
	if len(terms) == 0 || len(idx.docLen) == 0 {
		return nil
	}
	n := float64(len(idx.docLen))

	// A repeated query term contributes once per distinct term: BM25 sums
	// over query terms, and repeating one doesn't change the ranking.
	termWeight := make(map[string]int, len(terms))
	for _, term := range terms {
		termWeight[term]++
	}

	scores := make(map[string]float64)
	for term := range termWeight {
		docs, ok := idx.termDocs[term]
		if !ok {
			continue
		}
		idf := math.Log(1 + (n-float64(len(docs))+0.5)/(float64(len(docs))+0.5))
		for id, freq := range docs {
			tf := float64(freq)
			length := float64(idx.docLen[id])
			norm := tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*length/idx.avgLen))
			scores[id] += idf * norm
		}
	}
	if len(scores) == 0 {
		return nil
	}

	ranked := make([]RankedDoc, 0, len(scores))
	for id, score := range scores {
		ranked = append(ranked, RankedDoc{ID: id, Score: score})
	}
	return topKCapped(ranked, topK)
}

func (d RankedDoc) getID() string     { return d.ID }
func (d RankedDoc) getScore() float64 { return d.Score }
