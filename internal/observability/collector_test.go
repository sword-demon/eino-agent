package observability

import (
	"strings"
	"testing"
	"time"
)

// TestCollectorRecordsToolCallShape: input, output, duration and error are what the
// request asks for, so each has to survive the trip into the aggregate.
func TestCollectorRecordsToolCallShape(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	collector := New(Options{Now: func() time.Time { return now }})

	collector.ObserveToolCall(ToolCall{
		SessionID: "s1", Agent: "worker", Name: "terminal_exec",
		Input: "go test ./...", Output: "FAIL", Error: "exit 1",
		Duration: 2 * time.Second,
	})
	collector.ObserveToolCall(ToolCall{
		SessionID: "s1", Agent: "worker", Name: "terminal_exec",
		Input: "go build ./...", Output: "ok", Duration: time.Second,
	})

	snapshot := collector.Snapshot()
	stats, ok := snapshot.Tools["terminal_exec"]
	if !ok {
		t.Fatal("tool not recorded")
	}
	if stats.Calls != 2 || stats.Errors != 1 {
		t.Fatalf("calls/errors = %d/%d, want 2/1", stats.Calls, stats.Errors)
	}
	if stats.AverageDuration() != 1500*time.Millisecond {
		t.Fatalf("avg = %v", stats.AverageDuration())
	}
	if stats.MaxDuration != 2*time.Second {
		t.Fatalf("max = %v, want 2s", stats.MaxDuration)
	}
	if stats.LastError != "exit 1" {
		t.Fatalf("last error = %q", stats.LastError)
	}
	if got := stats.ErrorRate(); got != 0.5 {
		t.Fatalf("error rate = %v, want 0.5", got)
	}

	session := snapshot.Sessions["s1"]
	if session.ToolCalls != 2 || session.Errors != 1 {
		t.Fatalf("session = %+v, want the calls attributed", session)
	}

	recent := collector.RecentToolCalls()
	if len(recent) != 2 || recent[0].Input != "go test ./..." {
		t.Fatalf("recent = %+v, want both calls oldest first", recent)
	}
}

// TestCollectorRedactsAndTruncatesPayloads: a tool argument may legitimately contain a
// secret, and a tool output may be a whole file.
func TestCollectorRedactsAndTruncatesPayloads(t *testing.T) {
	collector := New(Options{
		MaxPayloadBytes: 64,
		Redact: func(value string) string {
			return strings.ReplaceAll(value, "sk-secret", "[REDACTED]")
		},
	})
	collector.ObserveToolCall(ToolCall{
		Name:   "http_request",
		Input:  "Authorization: Bearer sk-secret + padding to force truncation",
		Output: strings.Repeat("x", 100),
	})

	recent := collector.RecentToolCalls()
	if len(recent) != 1 {
		t.Fatalf("recent = %d", len(recent))
	}
	if strings.Contains(recent[0].Input, "sk-secret") {
		t.Fatalf("secret stored: %q", recent[0].Input)
	}
	if !strings.Contains(recent[0].Input, "[REDACTED]") {
		t.Fatalf("redaction did not run: %q", recent[0].Input)
	}
	// 64 payload bytes plus the ellipsis rune.
	if len(recent[0].Output) > 70 {
		t.Fatalf("output = %d bytes, want it truncated", len(recent[0].Output))
	}
	if !recent[0].Truncated {
		t.Fatal("truncation not flagged")
	}
}

// TestCollectorSessionCostAndLatency: the per-session register is what answers "which
// session spent the budget".
func TestCollectorSessionCostAndLatency(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	collector := New(Options{Now: func() time.Time { return now }})

	collector.ObserveSession("cheap", 100, 10, 100*time.Millisecond)
	collector.ObserveSession("cheap", 100, 10, 100*time.Millisecond)
	collector.ObserveSession("expensive", 5000, 900, time.Second)

	snapshot := collector.Snapshot()
	cheap := snapshot.Sessions["cheap"]
	if cheap.Turns != 2 || cheap.Tokens != 200 || cheap.AverageLatency() != 100*time.Millisecond {
		t.Fatalf("cheap = %+v", cheap)
	}
	ranked := collector.ExpensiveSessions(1)
	if len(ranked) != 1 || ranked[0].SessionID != "expensive" {
		t.Fatalf("ranked = %+v, want the expensive session first", ranked)
	}
}

// TestCollectorRuleTriggerAndBlockRate: a rule that fires but never blocks is the
// signal that it can be removed; a rule that blocks everything is a false-positive
// source.
func TestCollectorRuleTriggerAndBlockRate(t *testing.T) {
	collector := New(Options{})
	for i := 0; i < 4; i++ {
		collector.ObserveRule("router.filter.mention", i == 0)
	}
	collector.ObserveRule("router.dedupe.byte", false)

	snapshot := collector.Snapshot()
	mention := snapshot.Rules["router.filter.mention"]
	if mention.Triggers != 4 || mention.Blocked != 1 {
		t.Fatalf("mention = %+v", mention)
	}
	if got := mention.BlockRate(); got != 0.25 {
		t.Fatalf("block rate = %v, want 0.25", got)
	}
	dedupe := snapshot.Rules["router.dedupe.byte"]
	if dedupe.Triggers != 1 || dedupe.Blocked != 0 {
		t.Fatalf("dedupe = %+v, want a never-blocking rule visible as such", dedupe)
	}
}

func TestCollectorRecentIsBounded(t *testing.T) {
	collector := New(Options{MaxRecent: 3})
	for i := 0; i < 10; i++ {
		collector.ObserveToolCall(ToolCall{Name: "t"})
	}
	if got := len(collector.RecentToolCalls()); got != 3 {
		t.Fatalf("recent = %d, want the bound of 3", got)
	}
	if got := collector.Snapshot().Tools["t"].Calls; got != 10 {
		t.Fatalf("aggregate calls = %d, want every call counted", got)
	}
}
