package httpx_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/httpx"
	"eino-agent/internal/rag"
	"eino-agent/internal/store"
)

func ragTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newRAGRouter builds the production router with RAG wired in — the same
// path main.go takes: Deps.RAG set means the two /api/rag endpoints mount.
func newRAGRouter(deps httpx.Deps, indexer *rag.Indexer) http.Handler {
	deps.RAG = indexer
	h, _ := httpx.NewRouter(deps)
	return h
}

func newTestRAGSetup(t *testing.T, files map[string]string) (http.Handler, *rag.Indexer) {
	t.Helper()
	st, err := store.Open(":memory:", 1_000_000_000)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	root := t.TempDir()
	for name, content := range files {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	indexer, err := rag.NewIndexer(rag.IndexerOptions{
		Store:         st,
		WorkspaceRoot: root,
		BM25:          rag.NewBM25Index(),
		Vector:        rag.NewVectorIndex(),
	})
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}
	return newRAGRouter(httpx.Deps{WorkspaceRoot: root, Logger: ragTestLogger()}, indexer), indexer
}

func TestRAGRouterFlow(t *testing.T) {
	router, indexer := newTestRAGSetup(t, map[string]string{
		"main.go": "package main\n\n// error handling wraps errors\nfunc main() {}\n",
	})

	// 1. index
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rag/index", strings.NewReader(`{}`))
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("index code = %d, body = %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":0`) || !strings.Contains(body, `"files":1`) {
		t.Fatalf("index body = %s", body)
	}

	// 2. status
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/rag/status", nil))
	body = w.Body.String()
	if !strings.Contains(body, `"indexed_files":1`) || !strings.Contains(body, `"has_embedding":false`) {
		t.Fatalf("status body = %s", body)
	}

	// 3. retrieval over the freshly indexed content (ticket 14: 全链路含检索)
	retriever, err := rag.NewRetriever(rag.RetrieverOptions{
		BM25:   indexer.BM25Index(),
		Vector: indexer.VectorIndex(),
		Chunks: indexer.Chunks(),
	})
	if err != nil {
		t.Fatalf("NewRetriever: %v", err)
	}
	docs, err := retriever.Retrieve(context.Background(), "error handling")
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if len(docs) == 0 {
		t.Fatal("retrieval returned no docs after indexing")
	}
	if docs[0].MetaData["path"] != "main.go" {
		t.Fatalf("path = %v, want main.go", docs[0].MetaData["path"])
	}

	// 4. second index is idempotent
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/rag/index", strings.NewReader(`{}`)))
	body = w.Body.String()
	if !strings.Contains(body, `"files":0`) || !strings.Contains(body, `"skipped":1`) {
		t.Fatalf("second index body = %s", body)
	}
}

func TestRAGIndexRejectsOutsidePath(t *testing.T) {
	router, _ := newTestRAGSetup(t, nil)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rag/index", strings.NewReader(`{"path":"../outside"}`))
	router.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatalf("body = %s, want 400 envelope", w.Body.String())
	}
}

func TestRAGEndpointsWithoutIndexer(t *testing.T) {
	// Without Deps.RAG the endpoints are not mounted at all — 404 from gin.
	router, _ := httpx.NewRouter(httpx.Deps{WorkspaceRoot: t.TempDir(), Logger: ragTestLogger()})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/rag/index", strings.NewReader(`{}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("index without indexer code = %d, want 404", w.Code)
	}

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/rag/status", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status without indexer code = %d, want 404", w.Code)
	}
}

func TestRAGIndexSubPath(t *testing.T) {
	router, _ := newTestRAGSetup(t, map[string]string{
		"pkg/a.go": "package pkg\n\nfunc A() {}\n",
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rag/index", strings.NewReader(`{"path":"pkg"}`))
	router.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), `"files":1`) {
		t.Fatalf("sub-path index body = %s", w.Body.String())
	}
}
