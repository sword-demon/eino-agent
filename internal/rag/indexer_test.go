package rag

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/store"
)

func newTestIndexer(t *testing.T) (*Indexer, *store.Store, string) {
	t.Helper()
	st, err := store.Open(":memory:", 1_000_000_000)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	root := t.TempDir()
	files := map[string]string{
		"main.go":  "package main\n\n// error handling wraps errors with fmt.Errorf\nfunc main() {}\n",
		"doc.md":   "# 项目说明\n\n这是一个关于配额与限流的说明文档。\n",
		"skip.txt": "binary\x00content",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "hidden.go"), []byte("package git\n"), 0o644); err != nil {
		t.Fatalf("write hidden: %v", err)
	}

	idx, err := NewIndexer(IndexerOptions{
		Store:         st,
		WorkspaceRoot: root,
		BM25:          NewBM25Index(),
		Vector:        NewVectorIndex(),
	})
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}
	return idx, st, root
}

func TestIndexerRebuildIndexesTextFiles(t *testing.T) {
	idx, st, _ := newTestIndexer(t)
	result, err := idx.Rebuild(context.Background(), "")
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if result.Files != 2 {
		t.Fatalf("files = %d, want 2 (binary skipped)", result.Files)
	}
	if result.Chunks < 2 {
		t.Fatalf("chunks = %d, want >= 2", result.Chunks)
	}
	if result.DurationMS < 0 {
		t.Fatalf("duration = %d", result.DurationMS)
	}

	count, err := st.RAGChunkCount(context.Background(), idx.rootHash)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != result.Chunks {
		t.Fatalf("store count = %d, want %d", count, result.Chunks)
	}

	// The in-memory retriever side must see the chunks.
	if len(idx.chunks) != result.Chunks {
		t.Fatalf("memory chunks = %d, want %d", len(idx.chunks), result.Chunks)
	}
}

func TestIndexerSecondRebuildSkipsUnchanged(t *testing.T) {
	idx, _, _ := newTestIndexer(t)
	first, err := idx.Rebuild(context.Background(), "")
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := idx.Rebuild(context.Background(), "")
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.Files != 0 || second.Chunks != 0 {
		t.Fatalf("second rebuild = %+v, want 0 files 0 chunks", second)
	}
	if second.Skipped != first.Files {
		t.Fatalf("skipped = %d, want %d", second.Skipped, first.Files)
	}
}

func TestIndexerRebuildsChangedFileOnly(t *testing.T) {
	idx, _, root := newTestIndexer(t)
	if _, err := idx.Rebuild(context.Background(), ""); err != nil {
		t.Fatalf("first: %v", err)
	}
	changed, err := idx.changedPaths(context.Background())
	if err != nil {
		t.Fatalf("changes: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("changes after rebuild = %d, want 0", len(changed))
	}

	// Touch main.go: exactly it must come back as changed.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() { panic(\"changed\") }\n"), 0o644); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	changed, err = idx.changedPaths(context.Background())
	if err != nil {
		t.Fatalf("changes: %v", err)
	}
	if len(changed) != 1 || changed[0] != "main.go" {
		t.Fatalf("changed = %v, want [main.go]", changed)
	}

	result, err := idx.Rebuild(context.Background(), "")
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if result.Files != 1 {
		t.Fatalf("files = %d, want 1", result.Files)
	}
}

func TestIndexerSubPathOutsideRoot(t *testing.T) {
	idx, _, _ := newTestIndexer(t)
	if _, err := idx.Rebuild(context.Background(), filepath.Join("..", "elsewhere")); err == nil {
		t.Fatal("path outside workspace: want error")
	}
}

func TestIndexerSubPathIndexesOnlyThatDir(t *testing.T) {
	idx, _, root := newTestIndexer(t)
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.go"), []byte("package pkg\n\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result, err := idx.Rebuild(context.Background(), "pkg")
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if result.Files != 1 {
		t.Fatalf("files = %d, want 1", result.Files)
	}
}

func TestIndexerStatus(t *testing.T) {
	idx, _, _ := newTestIndexer(t)
	before := idx.Status()
	if before.IndexedFiles != 0 || before.Chunks != 0 {
		t.Fatalf("fresh status = %+v", before)
	}
	if _, err := idx.Rebuild(context.Background(), ""); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	after := idx.Status()
	if after.IndexedFiles != 2 {
		t.Fatalf("indexed_files = %d, want 2", after.IndexedFiles)
	}
	if after.Chunks < 2 {
		t.Fatalf("chunks = %d", after.Chunks)
	}
	if after.LastIndexedAt == "" {
		t.Fatal("last_indexed_at empty after rebuild")
	}
}

func TestIndexerWithoutEmbedderSkipsVectors(t *testing.T) {
	idx, st, _ := newTestIndexer(t)
	if _, err := idx.Rebuild(context.Background(), ""); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	loaded, err := st.LoadRAGChunks(context.Background(), idx.rootHash)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, chunk := range loaded {
		if chunk.Vector != nil {
			t.Fatalf("chunk %s has vector without embedder", chunk.Path)
		}
	}
	if idx.Status().HasEmbedding {
		t.Fatal("has_embedding = true, want false")
	}
}

func TestIndexerWithEmbedderStoresVectors(t *testing.T) {
	idx, st, _ := newTestIndexer(t)
	idx.embedder = &fakeEmbedder{vec: []float64{0.5, 0.5}}
	if _, err := idx.Rebuild(context.Background(), ""); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	loaded, err := st.LoadRAGChunks(context.Background(), idx.rootHash)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(loaded) == 0 {
		t.Fatal("no chunks stored")
	}
	for _, chunk := range loaded {
		if len(chunk.Vector) != 2 {
			t.Fatalf("chunk %s vector = %v, want dim 2", chunk.Path, chunk.Vector)
		}
	}
	if !idx.Status().HasEmbedding {
		t.Fatal("has_embedding = false, want true")
	}
}

func TestIndexerRootHashStableAndDistinct(t *testing.T) {
	_, _, root1 := newTestIndexer(t)
	_, _, root2 := newTestIndexer(t)
	h1, err := rootHashFor(root1)
	if err != nil {
		t.Fatalf("hash1: %v", err)
	}
	h1b, err := rootHashFor(root1)
	if err != nil {
		t.Fatalf("hash1b: %v", err)
	}
	h2, err := rootHashFor(root2)
	if err != nil {
		t.Fatalf("hash2: %v", err)
	}
	if h1 != h1b {
		t.Fatalf("same root hashed differently: %q vs %q", h1, h1b)
	}
	if h1 == h2 {
		t.Fatalf("different roots hashed equal: %q", h1)
	}
}

func TestIndexerCheckWorkspaceSwitchWarns(t *testing.T) {
	idx, st, root := newTestIndexer(t)
	if _, err := idx.Rebuild(context.Background(), ""); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	// Same root again: no warning possible, check must not fail.
	idx.CheckWorkspaceSwitch(context.Background())

	// Store a chunk under a foreign root hash: the check must detect it.
	_, err := st.StoreRAGChunks(context.Background(), "foreign-root", []store.RAGChunkInput{
		{Path: "x.go", StartLine: 1, EndLine: 2, ContentHash: "h", Content: "x"},
	})
	if err != nil {
		t.Fatalf("store foreign: %v", err)
	}
	var buf bytes.Buffer
	idx.logger = slog.New(slog.NewTextHandler(&buf, nil))
	idx.CheckWorkspaceSwitch(context.Background())
	if !strings.Contains(buf.String(), "different workspace root") {
		t.Fatalf("log = %q, want switch warning", buf.String())
	}
	_ = root
}
