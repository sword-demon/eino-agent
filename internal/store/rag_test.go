package store

import (
	"context"
	"math/rand"
	"testing"
)

func TestRAGChunkRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	chunks := []RAGChunkInput{
		{Path: "a.go", StartLine: 1, EndLine: 60, ContentHash: "h1", Content: "package a", Vector: []float64{0.5, -0.25, 1.0}},
		{Path: "a.go", StartLine: 51, EndLine: 110, ContentHash: "h2", Content: "func b()", Vector: nil},
		{Path: "b.md", StartLine: 1, EndLine: 30, ContentHash: "h3", Content: "# title", Vector: []float64{1, 2, 3}},
	}
	ids, err := st.StoreRAGChunks(ctx, "/repo", chunks)
	if err != nil {
		t.Fatalf("StoreRAGChunks: %v", err)
	}
	if len(ids) != 3 {
		t.Fatalf("ids = %d, want 3", len(ids))
	}

	loaded, err := st.LoadRAGChunks(ctx, "/repo")
	if err != nil {
		t.Fatalf("LoadRAGChunks: %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("loaded = %d, want 3", len(loaded))
	}
	if loaded[0].Path != "a.go" || loaded[0].StartLine != 1 || loaded[0].EndLine != 60 ||
		loaded[0].ContentHash != "h1" || loaded[0].Content != "package a" {
		t.Fatalf("chunk0 = %+v", loaded[0])
	}
	if len(loaded[0].Vector) != 3 || loaded[0].Vector[1] != -0.25 {
		t.Fatalf("chunk0 vector = %v", loaded[0].Vector)
	}
	if loaded[1].Vector != nil {
		t.Fatalf("chunk1 vector = %v, want nil", loaded[1].Vector)
	}
	if loaded[2].Vector[2] != 3 {
		t.Fatalf("chunk2 vector = %v", loaded[2].Vector)
	}

	count, err := st.RAGChunkCount(ctx, "/repo")
	if err != nil {
		t.Fatalf("RAGChunkCount: %v", err)
	}
	if count != 3 {
		t.Fatalf("count = %d, want 3", count)
	}

	// Another workspace root is invisible to /repo queries.
	other, err := st.LoadRAGChunks(ctx, "/other")
	if err != nil {
		t.Fatalf("LoadRAGChunks other: %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("other root loaded = %d, want 0", len(other))
	}
}

func TestRAGChunkRebuildReplacesPath(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{
		{Path: "a.go", StartLine: 1, EndLine: 10, Content: "old v1", Vector: []float64{1}},
		{Path: "b.go", StartLine: 1, EndLine: 10, Content: "keep", Vector: []float64{2}},
	}); err != nil {
		t.Fatalf("first store: %v", err)
	}
	// Rebuild a.go: its old rows must go, b.go survives.
	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{
		{Path: "a.go", StartLine: 1, EndLine: 10, Content: "new v2", Vector: []float64{9, 9}},
	}); err != nil {
		t.Fatalf("rebuild store: %v", err)
	}

	loaded, err := st.LoadRAGChunks(ctx, "/repo")
	if err != nil {
		t.Fatalf("LoadRAGChunks: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("loaded = %d, want 2", len(loaded))
	}
	if loaded[0].Content != "new v2" || len(loaded[0].Vector) != 2 {
		t.Fatalf("a.go after rebuild = %+v vector=%v", loaded[0], loaded[0].Vector)
	}
}

func TestRAGChunkDeletePathAndCount(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{
		{Path: "a.go", StartLine: 1, EndLine: 5, Content: "x"},
		{Path: "b.go", StartLine: 1, EndLine: 5, Content: "y"},
	}); err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := st.DeleteRAGChunksByPath(ctx, "/repo", "a.go"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	loaded, err := st.LoadRAGChunks(ctx, "/repo")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Path != "b.go" {
		t.Fatalf("loaded = %+v, want only b.go", loaded)
	}
}

func TestRAGChunkStoreValidation(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if _, err := st.StoreRAGChunks(ctx, "  ", []RAGChunkInput{{Path: "a.go", Content: "x"}}); err == nil {
		t.Fatal("empty root: want error")
	}
	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{{Path: "  ", Content: "x"}}); err == nil {
		t.Fatal("empty path: want error")
	}
	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{{Path: "a.go", StartLine: 5, EndLine: 2, Content: "x"}}); err == nil {
		t.Fatal("inverted lines: want error")
	}
	if err := st.DeleteRAGChunksByPath(ctx, "/repo", ""); err == nil {
		t.Fatal("delete empty path: want error")
	}
}

func TestRAGChunkLoadLargeVectors(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	vec := make([]float64, 1024)
	for i := range vec {
		vec[i] = rand.Float64()
	}
	if _, err := st.StoreRAGChunks(ctx, "/repo", []RAGChunkInput{
		{Path: "a.go", StartLine: 1, EndLine: 10, Content: "x", Vector: vec},
	}); err != nil {
		t.Fatalf("store: %v", err)
	}
	loaded, err := st.LoadRAGChunks(ctx, "/repo")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(loaded[0].Vector) != 1024 {
		t.Fatalf("vector dim = %d, want 1024", len(loaded[0].Vector))
	}
	for i := range vec {
		if loaded[0].Vector[i] != vec[i] {
			t.Fatalf("vector[%d] = %v, want %v", i, loaded[0].Vector[i], vec[i])
		}
	}
}
