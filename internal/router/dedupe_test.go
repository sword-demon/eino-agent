package router

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// countingTriage records how often the (stand-in for a model) triage ran and what
// it should answer.
type countingTriage struct {
	calls    atomic.Int64
	relevant bool
	reason   string
}

func (t *countingTriage) Screen(context.Context, ChannelEvent) (Verdict, error) {
	t.calls.Add(1)
	return Verdict{Relevant: t.relevant, Kind: KindChat, Reason: t.reason}, nil
}

func TestFingerprintDistinguishesAndNormalizes(t *testing.T) {
	base := ChannelEvent{Channel: "im", Actor: "alice", Body: "panic: nil map"}

	if FingerprintOf(base, "tenant-a") == FingerprintOf(base, "tenant-b") {
		t.Fatal("the same content under two permission scopes shared a fingerprint")
	}
	other := base
	other.Actor = "bob"
	if FingerprintOf(base, "") == FingerprintOf(other, "") {
		t.Fatal("two reporters shared a fingerprint")
	}
	other = base
	other.Channel = "github"
	if FingerprintOf(base, "") == FingerprintOf(other, "") {
		t.Fatal("two channels shared a fingerprint")
	}

	// Re-wrapped whitespace is the same bytes as far as a resend is concerned.
	spaced := base
	spaced.Body = "panic:   nil\n map"
	if FingerprintOf(base, "") != FingerprintOf(spaced, "") {
		t.Fatal("a re-wrapped resend produced a new fingerprint")
	}

	// Casing is preserved in the body: it matters in code and logs.
	cased := base
	cased.Body = "PANIC: nil map"
	if FingerprintOf(base, "") == FingerprintOf(cased, "") {
		t.Fatal("body casing was normalized away")
	}
}

// TestLayer1ShortCircuitsTransportDuplicate: the same delivery twice costs one
// triage call, not two.
func TestLayer1ShortCircuitsTransportDuplicate(t *testing.T) {
	triage := &countingTriage{relevant: true}
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     triage,
	})
	event := ChannelEvent{ID: "e1", Channel: "im", Actor: "alice", Body: "panic: nil map"}

	if _, err := rt.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "e2", Channel: "im", Actor: "alice", Body: "panic: nil map"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if !second.Duplicate || second.DedupeLayer != "transport" {
		t.Fatalf("second delivery = %+v, want a transport duplicate", second)
	}
	if got := triage.calls.Load(); got != 1 {
		t.Fatalf("triage ran %d times, want 1: the duplicate paid for a triage", got)
	}
	if got := rt.Stats().DedupedTransport; got != 1 {
		t.Fatalf("DedupedTransport = %d, want 1", got)
	}
}

// TestLayer2RemembersAFilteredVerdict: once content is judged noise, a retry after
// the transport window still costs no triage call.
func TestLayer2RemembersAFilteredVerdict(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	triage := &countingTriage{relevant: false, reason: "social noise"}
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     triage,
		Dedupe: DedupeOptions{
			ByteTTL:     time.Minute,
			FilteredTTL: time.Hour,
			Now:         func() time.Time { return now },
		},
	})
	event := ChannelEvent{ID: "n1", Channel: "im", Actor: "alice", Body: "+1"}

	first, err := rt.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !first.Filtered {
		t.Fatalf("first delivery was not filtered: %+v", first)
	}

	// Past the transport window, inside the verdict window.
	now = now.Add(10 * time.Minute)
	replay, err := rt.Handle(context.Background(), ChannelEvent{ID: "n2", Channel: "im", Actor: "alice", Body: "+1"})
	if err != nil {
		t.Fatalf("Handle replay: %v", err)
	}
	if !replay.Filtered || replay.DedupeLayer != "filtered_replay" {
		t.Fatalf("replay = %+v, want a filtered replay", replay)
	}
	if got := triage.calls.Load(); got != 1 {
		t.Fatalf("triage ran %d times; the verdict was not reused", got)
	}
	if got := rt.Stats().DedupedFiltered; got != 1 {
		t.Fatalf("DedupedFiltered = %d, want 1", got)
	}
}

// TestLayer3SoftThresholdDegradesToRules: at the soft threshold the model triage is
// withdrawn but screening continues on rules, so coverage does not collapse.
func TestLayer3SoftThresholdDegradesToRules(t *testing.T) {
	triage := &countingTriage{relevant: true}
	budget := NewBudget(BudgetOptions{
		Limit:       1000,
		CostPerCall: 900, // first call puts the window at 90%
		SoftRatio:   0.8,
		HardRatio:   1.0,
	})
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     triage,
		Filter:     RuleFilter{MentionNames: []string{"vetta"}},
		Budget:     budget,
	})

	// First event: within budget, so the model triage runs and admits.
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "a", Channel: "im", Body: "@vetta 看下这个"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := triage.calls.Load(); got != 1 {
		t.Fatalf("triage calls = %d, want 1 within budget", got)
	}

	// Second event: degraded. The model triage must not run, and the rule screen
	// still decides — here it drops a bare "+1".
	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "b", Channel: "im", Body: "+1"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if got := triage.calls.Load(); got != 1 {
		t.Fatalf("triage ran while degraded (calls=%d)", got)
	}
	if !second.Filtered {
		t.Fatalf("rule screen did not run while degraded: %+v", second)
	}
	if budget.Mode() != ModeRulesOnly {
		t.Fatalf("mode = %q, want rules_only", budget.Mode())
	}
}

// TestLayer3HardThresholdShedsNonWhitelisted: at the hard threshold only trusted
// sources are processed; everyone else is told the service is out of budget rather
// than silently retried forever.
func TestLayer3HardThresholdShedsNonWhitelisted(t *testing.T) {
	budget := NewBudget(BudgetOptions{
		Limit:       100,
		CostPerCall: 50,
		SoftRatio:   0.5,
		HardRatio:   0.9,
		Whitelist:   []string{"im:ops", "github"},
	})
	triage := &countingTriage{relevant: true}
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     triage,
		Budget:     budget,
	})
	// Burn the window: two calls at 50 tokens reach 100%.
	for _, id := range []string{"w1", "w2"} {
		if _, err := rt.Handle(context.Background(), ChannelEvent{ID: id, Channel: "github", Actor: "ops", Body: "panic " + id}); err != nil {
			t.Fatalf("Handle: %v", err)
		}
	}

	before := triage.calls.Load()
	shed, err := rt.Handle(context.Background(), ChannelEvent{ID: "shed", Channel: "im", Actor: "stranger", Body: "panic elsewhere"})
	if err != nil {
		t.Fatalf("Handle shed: %v", err)
	}
	if !shed.Filtered || shed.DedupeLayer != "budget" {
		t.Fatalf("non-whitelisted event = %+v, want a budget shed", shed)
	}
	if got := triage.calls.Load(); got != before {
		t.Fatal("a shed event reached the triage")
	}

	// A whitelisted source still works.
	trusted, err := rt.Handle(context.Background(), ChannelEvent{ID: "trusted", Channel: "im", Actor: "ops", Body: "panic from ops"})
	if err != nil {
		t.Fatalf("Handle trusted: %v", err)
	}
	if trusted.Filtered {
		t.Fatalf("whitelisted event was shed: %+v", trusted)
	}
	if got := rt.Stats().BudgetShed; got != 1 {
		t.Fatalf("BudgetShed = %d, want 1", got)
	}
}

// TestLayer4CatchesRephrasedDuplicate: the same request in different words is one
// piece of work, and the second wording must not reach the triage.
func TestLayer4CatchesRephrasedDuplicate(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{
		"登录报错 panic":     {1, 0},
		"登录的时候报错了 panic": {0.995, 0.1},
	}}
	triage := &countingTriage{relevant: true}
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     triage,
		Embedder:   embedder,
		Dedupe:     DedupeOptions{SemanticEnabled: true},
	})

	first, err := rt.Handle(context.Background(), ChannelEvent{ID: "s1", Channel: "im", Actor: "alice", Body: "登录报错 panic"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(first.TaskIDs) != 1 {
		t.Fatalf("first delivery produced no task: %+v", first)
	}

	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "s2", Channel: "im", Actor: "alice", Body: "登录的时候报错了 panic"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if !second.Duplicate || second.DedupeLayer != "semantic" {
		t.Fatalf("rephrased repeat = %+v, want a semantic duplicate", second)
	}
	if got := triage.calls.Load(); got != 1 {
		t.Fatalf("triage ran %d times; the paraphrase was not caught", got)
	}
	if got := rt.Stats().DedupedSemantic; got != 1 {
		t.Fatalf("DedupedSemantic = %d, want 1", got)
	}
}

// TestSemanticLayerIsSkippedWhileDegraded: the semantic layer is itself a model
// call, so it must obey the budget too.
func TestSemanticLayerIsSkippedWhileDegraded(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{"a": {1, 0}}}
	budget := NewBudget(BudgetOptions{Limit: 100, CostPerCall: 100, SoftRatio: 0.5, HardRatio: 0.99})
	rt := New(RouterOptions{
		Dispatcher: &fakeDispatcher{},
		Triage:     &countingTriage{relevant: true},
		Embedder:   embedder,
		Budget:     budget,
		Dedupe:     DedupeOptions{SemanticEnabled: true},
	})
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "x", Channel: "im", Body: "first"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	before := embedder.calls.Load()
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "y", Channel: "im", Body: "second"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if got := embedder.calls.Load(); got != before {
		t.Fatalf("the semantic layer embedded %d extra time(s) while degraded", got-before)
	}
}
