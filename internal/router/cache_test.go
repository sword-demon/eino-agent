package router

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubEmbedder returns a vector per text from a lookup table, so a test can say
// precisely which texts are near each other. Unknown texts get an orthogonal
// vector, which must never match.
type stubEmbedder struct {
	vectors map[string][]float64
	calls   atomic.Int64
}

func (e *stubEmbedder) EmbedStrings(_ context.Context, texts []string) ([][]float64, error) {
	e.calls.Add(1)
	out := make([][]float64, 0, len(texts))
	for _, text := range texts {
		if vector, ok := e.vectors[strings.TrimSpace(text)]; ok {
			out = append(out, vector)
			continue
		}
		out = append(out, []float64{0, 0, 1})
	}
	return out, nil
}

func TestSemanticCacheMatchesParaphrase(t *testing.T) {
	cache := NewSemanticCache(CacheOptions{})
	ctx := context.Background()
	stored := Result{TaskID: "task-1", Kind: KindRepro, Status: StatusOK, Output: "修复了空指针"}

	if _, hit := cache.Lookup(ctx, []float64{1, 0}, "m1", "p1"); hit {
		t.Fatal("empty cache reported a hit")
	}
	cache.Store(ctx, []float64{1, 0}, stored, "m1", "p1", "登录时报错")

	got, hit := cache.Lookup(ctx, []float64{0.98, 0.199}, "m1", "p1")
	if !hit {
		t.Fatal("a paraphrase of a stored report did not hit")
	}
	if got.TaskID != stored.TaskID || got.Output != stored.Output {
		t.Fatalf("cached result = %+v, want the stored one", got)
	}
	// An unrelated report must miss.
	if _, hit := cache.Lookup(ctx, []float64{0, 1}, "m1", "p1"); hit {
		t.Fatal("an unrelated report hit the cache")
	}
}

// TestSemanticCacheIsScopedByVersion: a result produced by another model, or for
// another permission scope, must never be served. This is the "stale or
// unauthorized reuse" guard, and it is enforced on lookup rather than by hoping
// the key hash differs.
func TestSemanticCacheIsScopedByVersion(t *testing.T) {
	cache := NewSemanticCache(CacheOptions{})
	ctx := context.Background()
	cache.Store(ctx, []float64{1, 0}, Result{TaskID: "t", Status: StatusOK}, "model-a", "perm-a", "text")

	if _, hit := cache.Lookup(ctx, []float64{1, 0}, "model-b", "perm-a"); hit {
		t.Fatal("a result from another model version was reused")
	}
	if _, hit := cache.Lookup(ctx, []float64{1, 0}, "model-a", "perm-b"); hit {
		t.Fatal("a result from another permission scope was reused")
	}
	if _, hit := cache.Lookup(ctx, []float64{1, 0}, "model-a", "perm-a"); !hit {
		t.Fatal("a matching entry did not hit")
	}
}

func TestSemanticCacheEvictsOldestAndExpires(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	cache := NewSemanticCache(CacheOptions{
		MaxEntries: 2,
		TTL:        time.Hour,
		Now:        func() time.Time { return now },
	})
	ctx := context.Background()

	cache.Store(ctx, []float64{1, 0}, Result{TaskID: "one", Status: StatusOK}, "m", "p", "one")
	now = now.Add(time.Minute)
	cache.Store(ctx, []float64{0, 1}, Result{TaskID: "two", Status: StatusOK}, "m", "p", "two")
	now = now.Add(time.Minute)
	cache.Store(ctx, []float64{0, 0, 1}, Result{TaskID: "three", Status: StatusOK}, "m", "p", "three")

	if got := cache.Len(); got != 2 {
		t.Fatalf("entries = %d, want the bound of 2", got)
	}
	if _, hit := cache.Lookup(ctx, []float64{1, 0}, "m", "p"); hit {
		t.Fatal("the least recently used entry survived eviction")
	}

	// TTL: everything stored before the hour is gone.
	now = now.Add(2 * time.Hour)
	if got := cache.Len(); got != 0 {
		t.Fatalf("entries = %d after TTL, want 0", got)
	}
}

// TestRouterCacheHitSkipsDecision: a hit must skip the decision entirely, which
// is what "no model call" means when the decision itself is model-backed.
func TestRouterCacheHitSkipsDecision(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{
		"登录页报错":      {1, 0},
		"登录页打不开了，报错": {0.99, 0.1},
	}}
	agent := &recordingAgent{}
	notifier := &recordingNotifier{}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		Notifier:     notifier,
		Agent:        agent,
		Embedder:     embedder,
		Cache:        NewSemanticCache(CacheOptions{}),
		ModelVersion: "model-v1",
	})

	// First event: dispatched, and its result is cached.
	first, err := rt.Handle(context.Background(), ChannelEvent{ID: "e1", Channel: "im", Subject: "登录页报错"})
	if err != nil {
		t.Fatalf("Handle first: %v", err)
	}
	if len(first.TaskIDs) != 1 {
		t.Fatalf("first task ids = %v", first.TaskIDs)
	}
	rt.OnTaskResult(Result{TaskID: first.TaskIDs[0], Kind: KindRepro, Status: StatusOK, Output: "已修复空指针"})

	// Second event is a paraphrase: cache hit, no decision, no dispatch.
	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "e2", Channel: "im", Subject: "登录页打不开了，报错"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if !second.CacheHit {
		t.Fatalf("paraphrase was not served from cache: %+v", second)
	}
	if len(second.TaskIDs) != 0 || len(dispatcher.recorded()) != 1 {
		t.Fatalf("a cache hit dispatched work (tasks=%v)", second.TaskIDs)
	}
	if agent.calls != 1 {
		t.Fatalf("the decision agent ran %d times, want 1 (the hit must skip it)", agent.calls)
	}
	if got := rt.Stats().CacheHits; got != 1 {
		t.Fatalf("cacheHits = %d, want 1", got)
	}

	// Two notifications are expected and both are correct: the first result was
	// delivered when the task finished, the second when the paraphrase hit the
	// cache. The cached one must carry the same answer.
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.texts) != 2 {
		t.Fatalf("notified %d times, want 2 (fresh result + cache hit)", len(notifier.texts))
	}
	if !strings.Contains(notifier.texts[1], "已修复空指针") {
		t.Fatalf("cached answer was not delivered: %q", notifier.texts[1])
	}
}

// TestRouterCacheMissWhenPermissionChanges: the same text under a different
// permission scope must be dispatched again, never answered from the cache.
func TestRouterCacheMissWhenPermissionChanges(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{"secret 报错": {1, 0}}}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		Embedder:     embedder,
		Cache:        NewSemanticCache(CacheOptions{}),
		ModelVersion: "model-v1",
	})

	first, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "p1", Channel: "im", Subject: "secret 报错",
		Metadata: map[string]string{"permission_version": "tenant-a"},
	})
	if err != nil {
		t.Fatalf("Handle first: %v", err)
	}
	rt.OnTaskResult(Result{TaskID: first.TaskIDs[0], Kind: KindRepro, Status: StatusOK, Output: "tenant-a answer"})

	second, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "p2", Channel: "im", Subject: "secret 报错",
		Metadata: map[string]string{"permission_version": "tenant-b"},
	})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if second.CacheHit {
		t.Fatal("a cached answer leaked across permission scopes")
	}
	if len(second.TaskIDs) != 1 {
		t.Fatalf("cross-scope event was not dispatched: %+v", second)
	}
}

// TestRouterDoesNotCacheFailures: serving a cached failure would deny a later
// attempt that might succeed.
func TestRouterDoesNotCacheFailures(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{"flaky 报错": {1, 0}}}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher: dispatcher,
		Embedder:   embedder,
		Cache:      NewSemanticCache(CacheOptions{}),
	})
	handled, err := rt.Handle(context.Background(), ChannelEvent{ID: "f1", Channel: "im", Subject: "flaky 报错"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	rt.OnTaskResult(Result{TaskID: handled.TaskIDs[0], Kind: KindRepro, Status: StatusFailed, Error: "boom"})
	if got := rt.Cache().Len(); got != 0 {
		t.Fatalf("cache holds %d entries after a failure, want 0", got)
	}
}

// TestExactRepeatMakesNoModelCall: a byte-identical report is answered from the
// exact index, so the embedder is never called. This is the only path that can
// honestly claim "skip all model calls".
func TestExactRepeatMakesNoModelCall(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{"同样的报错": {1, 0}}}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		Embedder:     embedder,
		Cache:        NewSemanticCache(CacheOptions{}),
		ModelVersion: "m",
	})

	first, err := rt.Handle(context.Background(), ChannelEvent{ID: "x1", Channel: "im", Subject: "同样的报错"})
	if err != nil {
		t.Fatalf("Handle first: %v", err)
	}
	rt.OnTaskResult(Result{TaskID: first.TaskIDs[0], Kind: KindRepro, Status: StatusOK, Output: "已修复"})
	if calls := embedder.calls.Load(); calls != 1 {
		t.Fatalf("embedder calls after first event = %d, want 1", calls)
	}

	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "x2", Channel: "im", Subject: "同样的报错"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	// The byte-fingerprint layer answers this before the result cache is even
	// consulted; either way no model call may happen.
	if !second.Duplicate && !second.CacheHit {
		t.Fatalf("exact repeat paid for a model call: %+v", second)
	}
	if calls := embedder.calls.Load(); calls != 1 {
		t.Fatalf("embedder calls after exact repeat = %d, want still 1", calls)
	}
	if len(dispatcher.recorded()) != 1 {
		t.Fatalf("exact repeat dispatched work")
	}
}

// TestRefusalIsFreeEvenWithCacheEnabled is the strongest form of the cost claim:
// when the gate refuses a report, not even the cache's embedding runs. The
// refusal path must be pure rule work.
func TestRefusalIsFreeEvenWithCacheEnabled(t *testing.T) {
	embedder := &stubEmbedder{}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
		Embedder:     embedder,
		Cache:        NewSemanticCache(CacheOptions{}),
		ModelVersion: "m",
	})

	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "free", Channel: "im", Body: "登录页打不开了，报错了",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if handled.Clarification == "" {
		t.Fatalf("the report was not refused: %+v", handled)
	}
	if calls := embedder.calls.Load(); calls != 0 {
		t.Fatalf("the refusal path called the embedder %d time(s); it must be free", calls)
	}
	if len(dispatcher.recorded()) != 0 {
		t.Fatal("the refusal path dispatched work")
	}
}

// TestStoreDoesNotOverwriteDistinctText: two reports that embed almost
// identically are still two reports. Replacing one with the other would destroy
// a real exact-match entry and make the next identical repeat pay again.
func TestStoreDoesNotOverwriteDistinctText(t *testing.T) {
	cache := NewSemanticCache(CacheOptions{Similarity: 0.9})
	ctx := context.Background()
	vector := []float64{1, 0}
	cache.Store(ctx, vector, Result{TaskID: "a", Status: StatusOK, Output: "A"}, "m", "p", "report A")
	cache.Store(ctx, vector, Result{TaskID: "b", Status: StatusOK, Output: "B"}, "m", "p", "report B")

	if got, hit := cache.LookupExact(ctx, "report A", "m", "p"); !hit || got.TaskID != "a" {
		t.Fatalf("exact entry for A was overwritten: %+v hit=%v", got, hit)
	}
	if got := cache.Len(); got != 2 {
		t.Fatalf("entries = %d, want both reports kept", got)
	}
}

// TestCachedAnswerIsReportedUnderTheAskingEvent: the reader must not see a task id
// from another user's run.
func TestCachedAnswerIsReportedUnderTheAskingEvent(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{
		"同文本":      {1, 0},
		"同文本，措辞不同": {0.99, 0.14},
	}}
	notifier := &recordingNotifier{}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher: dispatcher,
		Notifier:   notifier,
		Embedder:   embedder,
		Cache:      NewSemanticCache(CacheOptions{}),
	})

	first, _ := rt.Handle(context.Background(), ChannelEvent{ID: "ev-1", Channel: "im", Subject: "同文本"})
	rt.OnTaskResult(Result{TaskID: first.TaskIDs[0], Kind: KindRepro, Status: StatusOK, Output: "答案"})
	// A paraphrase: different bytes (so the transport layer lets it through),
	// near-identical vector (so the result cache answers it).
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "ev-2", Channel: "im", Subject: "同文本，措辞不同"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	last := notifier.texts[len(notifier.texts)-1]
	if strings.Contains(last, first.TaskIDs[0]) {
		t.Fatalf("cached notification shows the original task id: %q", last)
	}
	if !strings.Contains(last, "ev-2") {
		t.Fatalf("cached notification does not identify the asking event: %q", last)
	}
}
