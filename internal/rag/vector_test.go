package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ---- cosine search ----

func TestCosineSearch(t *testing.T) {
	idx := NewVectorIndex()
	idx.Add("v1", []float64{1, 0, 0})
	idx.Add("v2", []float64{0, 1, 0})
	idx.Add("v3", []float64{2, 0, 0}) // same direction as v1, longer

	ranked := idx.Search([]float64{1, 0, 0}, 3)
	if len(ranked) != 3 {
		t.Fatalf("ranked = %d, want 3", len(ranked))
	}
	// v1 and v3 are identical in direction (cosine 1) and must beat the
	// orthogonal v2 (cosine 0).
	if ranked[0].ID != "v1" && ranked[0].ID != "v3" {
		t.Fatalf("top = %s, want v1 or v3", ranked[0].ID)
	}
	if ranked[2].ID != "v2" {
		t.Fatalf("last = %s, want v2 (orthogonal)", ranked[2].ID)
	}
	if math.Abs(ranked[0].Score-1) > 1e-9 {
		t.Fatalf("cosine = %v, want 1", ranked[0].Score)
	}
}

func TestCosineSearchTopKAndEmpty(t *testing.T) {
	idx := NewVectorIndex()
	idx.Add("v1", []float64{1, 0})
	idx.Add("v2", []float64{0.9, 0.1})
	if got := idx.Search([]float64{1, 0}, 1); len(got) != 1 {
		t.Fatalf("topK 1 returned %d", len(got))
	}
	if got := idx.Search([]float64{1, 0}, 0); len(got) != 0 {
		t.Fatalf("topK 0 returned %d, want 0", len(got))
	}
	// Query with zero vector: cosine is undefined; nothing matches.
	if got := idx.Search([]float64{0, 0}, 5); len(got) != 0 {
		t.Fatalf("zero query returned %d, want 0", len(got))
	}
}

func TestCosineDimensionMismatch(t *testing.T) {
	idx := NewVectorIndex()
	idx.Add("v1", []float64{1, 0, 0})
	if got := idx.Search([]float64{1, 0}, 3); len(got) != 0 {
		t.Fatalf("mismatched-dim query returned %d, want 0 (skipped)", len(got))
	}
	idx.Add("bad", []float64{1, 0})
	if got := idx.Search([]float64{1, 0, 0}, 3); len(got) != 1 {
		t.Fatalf("mismatched-dim doc must be skipped, got %d", len(got))
	}
	if err := idx.Add("zero", []float64{}); err == nil {
		t.Fatal("empty vector: want error")
	}
}

func TestVectorIndexRemove(t *testing.T) {
	idx := NewVectorIndex()
	idx.Add("v1", []float64{1, 0})
	idx.Add("v2", []float64{0.5, 0.5})
	idx.Remove("v1")
	got := idx.Search([]float64{1, 0}, 5)
	if len(got) != 1 || got[0].ID != "v2" {
		t.Fatalf("after remove = %+v, want only v2", got)
	}
	idx.Remove("not-there") // no-op, no panic
}

// ---- embedder against a mock OpenAI-compatible endpoint ----

type embReq struct {
	Input []string `json:"input"`
	Model string   `json:"model"`
}

func newMockEmbeddingServer(t *testing.T, dims int, fail bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
			return
		}
		var req embReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/embeddings" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		resp := struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}{}
		for range req.Input {
			vec := make([]float64, dims)
			for i := range vec {
				vec[i] = 0.1
			}
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			}{Index: len(resp.Data), Embedding: vec})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func TestOpenAIEmbedderBatchesAndOrders(t *testing.T) {
	var batches [][]int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		batches = append(batches, []int{len(req.Input)})
		resp := struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}{}
		for _, text := range req.Input {
			// Marker lets us verify output order matches input order.
			vec := []float64{float64(len(text)), 1}
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			}{Index: len(resp.Data), Embedding: vec})
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	emb, err := NewOpenAIEmbedder(context.Background(), EmbedderOptions{
		BaseURL:   srv.URL,
		APIKey:    "test-key",
		Model:     "test-model",
		BatchSize: 2,
	})
	if err != nil {
		t.Fatalf("NewOpenAIEmbedder: %v", err)
	}
	texts := []string{"a", "bb", "ccc", "dddd", "eeeee"}
	vecs, err := emb.EmbedStrings(context.Background(), texts)
	if err != nil {
		t.Fatalf("EmbedStrings: %v", err)
	}
	if len(vecs) != 5 {
		t.Fatalf("vecs = %d, want 5", len(vecs))
	}
	// Order preserved across batches: vec[i] corresponds to texts[i].
	for i, text := range texts {
		if len(vecs[i]) != 2 || vecs[i][0] != float64(len(text)) {
			t.Fatalf("vec[%d] = %v, want [%d,1]", i, vecs[i], len(text))
		}
	}
	// 5 items at batch size 2 -> 3 batches: 2, 2, 1.
	if len(batches) != 3 || batches[0][0] != 2 || batches[1][0] != 2 || batches[2][0] != 1 {
		t.Fatalf("batch sizes = %v, want [2 2 1]", batches)
	}
}

func TestOpenAIEmbedderEmptyInput(t *testing.T) {
	emb, err := NewOpenAIEmbedder(context.Background(), EmbedderOptions{
		BaseURL: "http://127.0.0.1:1", APIKey: "k", Model: "m", BatchSize: 4,
	})
	if err != nil {
		t.Fatalf("NewOpenAIEmbedder: %v", err)
	}
	vecs, err := emb.EmbedStrings(context.Background(), nil)
	if err != nil || len(vecs) != 0 {
		t.Fatalf("empty input: (%v, %d), want nil, 0", err, len(vecs))
	}
}

func TestOpenAIEmbedderFailure(t *testing.T) {
	srv := newMockEmbeddingServer(t, 3, true)
	defer srv.Close()

	emb, err := NewOpenAIEmbedder(context.Background(), EmbedderOptions{
		BaseURL: srv.URL, APIKey: "test-key", Model: "m", BatchSize: 4,
	})
	if err != nil {
		t.Fatalf("NewOpenAIEmbedder: %v", err)
	}
	_, err = emb.EmbedStrings(context.Background(), []string{"x"})
	if err == nil {
		t.Fatal("server 500: want error")
	}
	if !strings.Contains(err.Error(), "embedding") {
		t.Fatalf("err = %v, want embedding-prefixed", err)
	}
}

func TestOpenAIEmbedderCountMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Server returns fewer vectors than inputs.
		_, _ = fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,2]}]}`)
	}))
	defer srv.Close()

	emb, err := NewOpenAIEmbedder(context.Background(), EmbedderOptions{
		BaseURL: srv.URL, APIKey: "k", Model: "m", BatchSize: 4,
	})
	if err != nil {
		t.Fatalf("NewOpenAIEmbedder: %v", err)
	}
	_, err = emb.EmbedStrings(context.Background(), []string{"a", "b"})
	if err == nil || !errors.Is(err, ErrEmbeddingCountMismatch) {
		t.Fatalf("err = %v, want ErrEmbeddingCountMismatch", err)
	}
}

func TestEmbedderOptionsValidation(t *testing.T) {
	cases := []struct {
		name string
		opts EmbedderOptions
	}{
		{"no base url", EmbedderOptions{APIKey: "k", Model: "m"}},
		{"no model", EmbedderOptions{BaseURL: "http://x", APIKey: "k"}},
		{"batch size 0", EmbedderOptions{BaseURL: "http://x", APIKey: "k", Model: "m", BatchSize: 0}},
	}
	for _, tc := range cases {
		if _, err := NewOpenAIEmbedder(context.Background(), tc.opts); err == nil {
			t.Fatalf("%s: want error", tc.name)
		}
	}
}
