package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	einoEmbedding "github.com/cloudwego/eino/components/embedding"

	"eino-agent/internal/store"
	"eino-agent/internal/tool"
)

// skippedWalkDirs mirrors the workspace tool's scan exclusions (internal
// there; declared here to keep rag free of a tool import). Both lists must
// move together when the scan convention changes.
var skippedWalkDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"data":         true,
	"dist":         true,
	"build":        true,
	"target":       true,
}

// Indexer is the RAG indexing pipeline: workspace walk → chunk → skip
// unchanged by content hash → embed (optional) → persist to SQLite → refresh
// the in-memory search indexes the retriever reads. It owns the D5 startup
// check (workspace switch detection) because it is the only component that
// knows both the workspace root and the stored root hash.
type Indexer struct {
	store         *store.Store
	embedder      einoEmbedding.Embedder
	embedModel    string
	workspaceRoot string
	rootHash      string
	bm25          *BM25Index
	vector        *VectorIndex
	chunks        map[string]IndexedChunk
	logger        *slog.Logger

	indexedFiles  int
	chunkCount    int
	lastIndexedAt string
}

// IndexerOptions wires the pipeline. Store and WorkspaceRoot are required;
// the embedder is optional — without it indexing still builds the BM25 side.
type IndexerOptions struct {
	Store         *store.Store
	Embedder      einoEmbedding.Embedder
	EmbedModel    string
	WorkspaceRoot string
	BM25          *BM25Index
	Vector        *VectorIndex
	Logger        *slog.Logger
}

// NewIndexer validates the wiring and performs the D5 startup check: when the
// store already holds chunks hashed under a different workspace root, that is
// logged as a warning (the old index stays but lookups by the new root hash
// see nothing until a rebuild).
func NewIndexer(opts IndexerOptions) (*Indexer, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("rag indexer requires a store")
	}
	root := strings.TrimSpace(opts.WorkspaceRoot)
	if root == "" {
		return nil, fmt.Errorf("rag indexer requires a workspace root")
	}
	if opts.BM25 == nil {
		return nil, fmt.Errorf("rag indexer requires a bm25 index")
	}
	hash, err := rootHashFor(root)
	if err != nil {
		return nil, fmt.Errorf("hash workspace root: %w", err)
	}
	idx := &Indexer{
		store:         opts.Store,
		embedder:      opts.Embedder,
		embedModel:    opts.EmbedModel,
		workspaceRoot: root,
		rootHash:      hash,
		bm25:          opts.BM25,
		vector:        opts.Vector,
		chunks:        make(map[string]IndexedChunk),
		logger:        opts.Logger,
	}
	idx.loadExisting()
	return idx, nil
}

// loadExisting pulls a persisted index back into memory so retrieval works
// right after restart without re-embedding (spec user story 2).
func (idx *Indexer) loadExisting() {
	stored, err := idx.store.LoadRAGChunks(context.Background(), idx.rootHash)
	if err != nil {
		idx.warn("rag index load failed; rebuild to restore retrieval", "error", err)
		return
	}
	if len(stored) == 0 {
		return
	}
	files := make(map[string]bool)
	for _, chunk := range stored {
		id := chunkID(chunk.Path, chunk.StartLine, chunk.EndLine)
		idx.bm25.Add(id, chunk.Content)
		if len(chunk.Vector) > 0 && idx.vector != nil {
			_ = idx.vector.Add(id, chunk.Vector)
		}
		idx.chunks[id] = IndexedChunk{
			Path:      chunk.Path,
			StartLine: chunk.StartLine,
			EndLine:   chunk.EndLine,
			Content:   chunk.Content,
		}
		files[chunk.Path] = true
	}
	idx.indexedFiles = len(files)
	idx.chunkCount = len(stored)
}

// RebuildResult is the POST /api/rag/index payload.
type RebuildResult struct {
	Files      int   `json:"files"`
	Chunks     int   `json:"chunks"`
	Skipped    int   `json:"skipped"`
	DurationMS int64 `json:"duration_ms"`
}

// Rebuild re-indexes the workspace (or one subdirectory of it). Unchanged
// files (same content hash) are skipped; changed files get their old chunks
// replaced and, with an embedder configured, freshly embedded.
func (idx *Indexer) Rebuild(ctx context.Context, subPath string) (RebuildResult, error) {
	start := time.Now()
	base := idx.workspaceRoot
	if strings.TrimSpace(subPath) != "" {
		resolved, err := idx.resolveSubPath(subPath)
		if err != nil {
			return RebuildResult{}, err
		}
		base = resolved
	}

	changed, skipped, err := idx.changesFor(ctx, base)
	if err != nil {
		return RebuildResult{}, err
	}
	if len(changed) == 0 {
		return RebuildResult{Skipped: skipped, DurationMS: time.Since(start).Milliseconds()}, nil
	}

	chunks, vectors := idx.chunkAndEmbed(ctx, changed)
	if err := idx.persist(ctx, chunks, vectors); err != nil {
		return RebuildResult{}, err
	}
	idx.refreshMemory(changed, chunks, vectors)

	idx.indexedFiles = idx.indexedFileCount()
	idx.chunkCount = len(idx.chunks)
	idx.lastIndexedAt = time.Now().UTC().Format(time.RFC3339)
	return RebuildResult{
		Files:      len(changed),
		Chunks:     len(chunks),
		Skipped:    skipped,
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

// fileState is one walkable text file with its fresh chunk set.
type fileState struct {
	path   string // workspace-relative, slash-separated
	chunks []Chunk
}

// chunkSignature joins one file's chunk hashes in order: identical when the
// chunk boundaries and contents are identical.
func chunkSignature(chunks []Chunk) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString(c.Hash)
	}
	return b.String()
}

// changesFor walks base and returns the files whose chunk set differs from
// the stored index, plus how many were skipped as unchanged. Comparison is by
// chunk hash sequence (the chunker's SHA-256), not the whole file: identical
// content yields identical chunks, and a changed file yields a different
// sequence. The walk mirrors the workspace tool's scan conventions: skip
// .git-like dirs, symlinks, non-regular files and oversize or binary files.
func (idx *Indexer) changesFor(ctx context.Context, base string) (changed []fileState, skipped int, err error) {
	limits := tool.DefaultLimits()
	storedHashes, err := idx.storedFileHashes(ctx)
	if err != nil {
		return nil, 0, err
	}
	walkErr := filepath.WalkDir(base, func(path string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if path != base && skippedWalkDirs[entry.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || info.Size() > int64(limits.SearchMaxFileBytes) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.IndexByte(string(data), 0) >= 0 {
			return nil
		}
		rel, err := filepath.Rel(idx.workspaceRoot, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		chunks := ChunkLinesWithLimit(rel, string(data), int64(limits.SearchMaxFileBytes))
		signature := chunkSignature(chunks)
		if signature == "" {
			// Unchunkable (empty/blank) file: nothing to store, and nothing
			// stored before means it was never indexed — not "changed".
			if _, indexed := storedHashes[rel]; !indexed {
				return nil
			}
			changed = append(changed, fileState{path: rel, chunks: chunks})
			return nil
		}
		if signature == storedHashes[rel] {
			skipped++
			return nil
		}
		changed = append(changed, fileState{path: rel, chunks: chunks})
		return nil
	})
	if walkErr != nil {
		return nil, 0, walkErr
	}
	return changed, skipped, nil
}

// changedPaths lists the workspace-relative paths a fresh walk would
// re-index. Test helper — production callers use Rebuild directly.
func (idx *Indexer) changedPaths(ctx context.Context) ([]string, error) {
	changed, _, err := idx.changesFor(ctx, idx.workspaceRoot)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(changed))
	for i, f := range changed {
		paths[i] = f.path
	}
	return paths, nil
}

// chunkAndEmbed flattens the walked chunk sets and, with an embedder, embeds
// the chunks in one batch (order preserved chunk-by-chunk).
func (idx *Indexer) chunkAndEmbed(ctx context.Context, files []fileState) ([]store.RAGChunkInput, [][]float64) {
	var chunks []store.RAGChunkInput
	for _, f := range files {
		for _, c := range f.chunks {
			chunks = append(chunks, store.RAGChunkInput{
				Path:        c.Path,
				StartLine:   c.StartLine,
				EndLine:     c.EndLine,
				ContentHash: c.Hash,
				Content:     c.Content,
			})
		}
	}
	if idx.embedder == nil || len(chunks) == 0 {
		return chunks, nil
	}
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Content
	}
	vectors, err := idx.embedder.EmbedStrings(ctx, texts)
	if err != nil {
		// Embedding is an optimisation, not a requirement: the text index is
		// still valid, so degrade to BM25-only and say so (spec D7).
		idx.warn("rag embedding failed; indexing continues without vectors", "error", err)
		return chunks, nil
	}
	return chunks, vectors
}

// persist writes the new chunks transactionally. StoreRAGChunks already
// replaces per-path rows, so stale chunks of changed files are gone.
func (idx *Indexer) persist(ctx context.Context, chunks []store.RAGChunkInput, vectors [][]float64) error {
	if len(chunks) == 0 {
		return nil
	}
	inputs := chunks
	if vectors != nil {
		inputs = make([]store.RAGChunkInput, len(chunks))
		copy(inputs, chunks)
		for i := range inputs {
			if i < len(vectors) {
				inputs[i].Vector = vectors[i]
			}
		}
	}
	_, err := idx.store.StoreRAGChunks(ctx, idx.rootHash, inputs)
	return err
}

// refreshMemory mirrors the persisted state into the in-memory indexes the
// retriever searches.
func (idx *Indexer) refreshMemory(changed []fileState, chunks []store.RAGChunkInput, vectors [][]float64) {
	for _, f := range changed {
		// Drop the file's old chunks from the indexes; store rows are already
		// replaced by persist, the memory side needs the same treatment.
		for id, chunk := range idx.chunks {
			if chunk.Path == f.path {
				idx.bm25.Remove(id)
				if idx.vector != nil {
					idx.vector.Remove(id)
				}
				delete(idx.chunks, id)
			}
		}
	}
	for i, c := range chunks {
		id := chunkID(c.Path, c.StartLine, c.EndLine)
		idx.bm25.Add(id, c.Content)
		if idx.vector != nil && i < len(vectors) {
			_ = idx.vector.Add(id, vectors[i])
		}
		idx.chunks[id] = IndexedChunk{
			Path:      c.Path,
			StartLine: c.StartLine,
			EndLine:   c.EndLine,
			Content:   c.Content,
		}
	}
}

// storedFileHashes reconstructs path → chunk hash signature from the stored
// rows (chunk hashes joined in row order, which is path + start_line order),
// so unchanged files are recognised by an identical signature.
func (idx *Indexer) storedFileHashes(ctx context.Context) (map[string]string, error) {
	stored, err := idx.store.LoadRAGChunks(ctx, idx.rootHash)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]string, len(stored))
	for _, chunk := range stored {
		hashes[chunk.Path] += chunk.ContentHash
	}
	return hashes, nil
}

// indexedFileCount counts the distinct file paths held in memory. It counts
// the whole index, not just the last rebuild's subtree: indexed_files is a
// property of the index, whatever subset the latest pass covered.
func (idx *Indexer) indexedFileCount() int {
	files := make(map[string]bool)
	for _, chunk := range idx.chunks {
		files[chunk.Path] = true
	}
	return len(files)
}

// ErrRAGPathOutside marks a caller-supplied index path that leaves the
// workspace; the HTTP layer maps it to a 400 envelope.
var ErrRAGPathOutside = errors.New("rag index path must stay inside the workspace")

// resolveSubPath validates a caller-supplied sub-path against the workspace
// root. Anything outside the workspace is rejected (the HTTP layer surfaces
// it as 400).
func (idx *Indexer) resolveSubPath(subPath string) (string, error) {
	clean := filepath.Clean(subPath)
	if filepath.IsAbs(clean) {
		return "", fmt.Errorf("%w: %q must be relative to the workspace root", ErrRAGPathOutside, subPath)
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrRAGPathOutside, subPath)
	}
	return filepath.Join(idx.workspaceRoot, clean), nil
}

// RootHash exposes the workspace identity hash for the status endpoint and
// the D5 startup check.
func (idx *Indexer) RootHash() string { return idx.rootHash }

// BM25Index exposes the in-memory BM25 index for retriever assembly.
func (idx *Indexer) BM25Index() *BM25Index { return idx.bm25 }

// VectorIndex exposes the in-memory vector index for retriever assembly.
func (idx *Indexer) VectorIndex() *VectorIndex { return idx.vector }

// Chunks exposes the in-memory chunk map so the retriever can be assembled
// from the same state the indexer maintains. The map is shared by reference:
// a rebuild refreshes it in place and the retriever sees the new chunks.
func (idx *Indexer) Chunks() map[string]IndexedChunk { return idx.chunks }

// CheckWorkspaceSwitch is the D5 startup check: when the store holds chunks
// under a root hash other than the current workspace's, the index belongs to
// another workspace (the root moved or the checkout changed). Warn only —
// the stale rows stay until a rebuild replaces them under the new hash.
func (idx *Indexer) CheckWorkspaceSwitch(ctx context.Context) {
	hashes, err := idx.store.DistinctRAGRootHashes(ctx)
	if err != nil {
		idx.warn("rag startup check failed", "error", err)
		return
	}
	for _, hash := range hashes {
		if hash != idx.rootHash {
			idx.warn("rag index belongs to a different workspace root; run POST /api/rag/index to rebuild",
				"stored_root", hash, "current_root", idx.rootHash)
			return
		}
	}
}

// Status snapshots the index shape for GET /api/rag/status.
func (idx *Indexer) Status() IndexStatus {
	dimensions := 0
	if idx.vector != nil {
		dimensions = idx.vector.Dimensions()
	}
	return IndexStatus{
		IndexedFiles:  idx.indexedFiles,
		Chunks:        idx.chunkCount,
		HasEmbedding:  idx.embedder != nil,
		Model:         idx.embedModel,
		Dimensions:    dimensions,
		LastIndexedAt: idx.lastIndexedAt,
	}
}

func (idx *Indexer) warn(msg string, args ...any) {
	if idx.logger != nil {
		idx.logger.Warn(msg, args...)
	}
}

// chunkID is the doc id used across BM25, vector index and the chunk map.
func chunkID(path string, startLine, endLine int) string {
	return fmt.Sprintf("%s:%d-%d", path, startLine, endLine)
}

// rootHashFor hashes the absolute workspace root so a workspace switch is
// detectable without storing the path itself.
func rootHashFor(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:8]), nil
}
