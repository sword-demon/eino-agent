package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func strPtr(value string) *string  { return &value }
func microsPtr(value int64) *int64 { return &value }

func newModelCall(id, turnID, sessionID, agent, model string, started time.Time) ModelCall {
	return ModelCall{
		ID:               id,
		TraceID:          "trace-" + id,
		TurnID:           turnID,
		SessionID:        sessionID,
		Agent:            agent,
		Model:            model,
		PromptTokens:     1000,
		CachedTokens:     400,
		CompletionTokens: 100,
		TotalTokens:      1100,
		CostMicros:       microsPtr(160),
		Currency:         "CNY",
		PriceVersion:     "2026-01",
		Status:           "ok",
		StartedAt:        started,
		DurationMS:       120,
	}
}

func newSpan(id, traceID, turnID, sessionID, name string, started time.Time) Span {
	return Span{
		ID:         id,
		TraceID:    traceID,
		TurnID:     turnID,
		SessionID:  sessionID,
		Name:       name,
		Kind:       "internal",
		Status:     "ok",
		StartedAt:  started,
		DurationMS: 50,
		Attributes: "{}",
	}
}

func TestSaveTelemetryAndListByTurnAndSession(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	first := newModelCall("call-1", "turn-1", "session-1", "compose", "deepseek-flash", base)
	second := newModelCall("call-2", "turn-1", "session-1", "repo_analyzer", "deepseek-flash", base.Add(time.Second))
	second.MessageID = strPtr("message-1")
	second.CostMicros = nil
	second.Currency = ""
	second.PriceVersion = ""
	other := newModelCall("call-3", "turn-2", "session-1", "compose", "deepseek-flash", base.Add(2*time.Second))

	spans := []Span{
		newSpan("span-1", "trace-1", "turn-1", "session-1", "turn", base),
		newSpan("span-2", "trace-1", "turn-1", "session-1", "model.call", base.Add(time.Second)),
		newSpan("span-3", "trace-2", "turn-2", "session-1", "turn", base.Add(2*time.Second)),
	}
	if err := st.SaveTelemetry(ctx, []ModelCall{first, second, other}, spans); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	byTurn, err := st.ListModelCallsByTurn(ctx, "turn-1")
	if err != nil {
		t.Fatalf("ListModelCallsByTurn: %v", err)
	}
	if len(byTurn) != 2 || byTurn[0].ID != "call-1" || byTurn[1].ID != "call-2" {
		t.Fatalf("by turn = %+v, want call-1 then call-2", byTurn)
	}
	if byTurn[1].MessageID == nil || *byTurn[1].MessageID != "message-1" {
		t.Fatalf("message id = %v, want message-1", byTurn[1].MessageID)
	}
	if byTurn[1].CostMicros != nil {
		t.Fatalf("unpriced cost = %v, want nil", *byTurn[1].CostMicros)
	}

	bySession, err := st.ListModelCallsBySession(ctx, "session-1")
	if err != nil {
		t.Fatalf("ListModelCallsBySession: %v", err)
	}
	if len(bySession) != 3 {
		t.Fatalf("by session = %d calls, want 3", len(bySession))
	}
	if bySession[0].TraceID != "trace-call-1" {
		t.Fatalf("trace id = %q", bySession[0].TraceID)
	}

	spansByTrace, err := st.ListSpansByTrace(ctx, "trace-1")
	if err != nil {
		t.Fatalf("ListSpansByTrace: %v", err)
	}
	if len(spansByTrace) != 2 || spansByTrace[0].ID != "span-1" || spansByTrace[1].ID != "span-2" {
		t.Fatalf("spans by trace = %+v", spansByTrace)
	}
}

func TestSaveTelemetryIsAtomic(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	call := newModelCall("call-1", "turn-1", "session-1", "compose", "deepseek-flash", base)

	// A duplicate span primary key fails inside the transaction, so the model
	// call inserted before it must be rolled back too.
	err := st.SaveTelemetry(ctx, []ModelCall{call}, []Span{
		newSpan("dup", "trace-1", "turn-1", "session-1", "turn", base),
		newSpan("dup", "trace-1", "turn-1", "session-1", "model.call", base),
	})
	if err == nil {
		t.Fatal("SaveTelemetry accepted duplicate span ids")
	}

	calls, listErr := st.ListModelCallsByTurn(ctx, "turn-1")
	if listErr != nil {
		t.Fatalf("ListModelCallsByTurn: %v", listErr)
	}
	if len(calls) != 0 {
		t.Fatalf("model calls persisted after failed batch: %+v", calls)
	}
}

func TestSaveTelemetryValidatesRecords(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	if err := st.SaveTelemetry(ctx, nil, nil); err != nil {
		t.Fatalf("SaveTelemetry empty: %v", err)
	}
	missingID := newModelCall("", "turn-1", "session-1", "compose", "deepseek-flash", base)
	if err := st.SaveTelemetry(ctx, []ModelCall{missingID}, nil); err == nil {
		t.Fatal("SaveTelemetry accepted a model call without an id")
	}
	missingName := newSpan("span-1", "trace-1", "turn-1", "session-1", "", base)
	if err := st.SaveTelemetry(ctx, nil, []Span{missingName}); err == nil {
		t.Fatal("SaveTelemetry accepted a span without a name")
	}
}

func TestSaveTelemetryRejectsNegativeValues(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	negativePrompt := newModelCall("call-1", "turn-1", "session-1", "compose", "m", base)
	negativePrompt.PromptTokens = -1
	if err := st.SaveTelemetry(ctx, []ModelCall{negativePrompt}, nil); err == nil {
		t.Fatal("SaveTelemetry accepted negative prompt tokens")
	}

	negativeCost := newModelCall("call-2", "turn-1", "session-1", "compose", "m", base)
	negativeCost.CostMicros = microsPtr(-1)
	if err := st.SaveTelemetry(ctx, []ModelCall{negativeCost}, nil); err == nil {
		t.Fatal("SaveTelemetry accepted negative cost micros")
	}

	// An unpriced call is valid: only a present, negative cost is rejected.
	unpriced := newModelCall("call-3", "turn-1", "session-1", "compose", "m", base)
	unpriced.CostMicros = nil
	if err := st.SaveTelemetry(ctx, []ModelCall{unpriced}, nil); err != nil {
		t.Fatalf("SaveTelemetry rejected a nil cost: %v", err)
	}
}

func TestAggregateModelCalls(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	a := newModelCall("a", "turn-1", "session-1", "compose", "model-a", base)
	b := newModelCall("b", "turn-1", "session-1", "repo_analyzer", "model-a", base.Add(time.Minute))
	c := newModelCall("c", "turn-2", "session-2", "compose", "model-b", base.Add(2*time.Minute))
	c.CostMicros = nil // unpriced
	c.Currency = ""
	c.PriceVersion = ""
	if err := st.SaveTelemetry(ctx, []ModelCall{a, b, c}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	byModel, err := st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "model"})
	if err != nil {
		t.Fatalf("AggregateModelCalls model: %v", err)
	}
	if len(byModel) != 2 {
		t.Fatalf("model groups = %+v, want 2", byModel)
	}
	if byModel[0].Key != "model-a" || byModel[0].ModelCalls != 2 || byModel[0].CostMicros != 320 {
		t.Fatalf("model-a row = %+v", byModel[0])
	}
	if byModel[0].PromptTokens != 2000 || byModel[0].CachedTokens != 800 ||
		byModel[0].CompletionTokens != 200 || byModel[0].TotalTokens != 2200 {
		t.Fatalf("model-a token sums = %+v", byModel[0])
	}
	if byModel[1].Key != "model-b" || byModel[1].UnpricedCalls != 1 || byModel[1].CostMicros != 0 {
		t.Fatalf("model-b row = %+v", byModel[1])
	}

	byAgent, err := st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "agent"})
	if err != nil {
		t.Fatalf("AggregateModelCalls agent: %v", err)
	}
	if len(byAgent) != 2 || byAgent[0].Key != "compose" || byAgent[0].ModelCalls != 2 {
		t.Fatalf("agent groups = %+v", byAgent)
	}

	bySession, err := st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "session"})
	if err != nil {
		t.Fatalf("AggregateModelCalls session: %v", err)
	}
	if len(bySession) != 2 || bySession[1].Key != "session-2" || bySession[1].UnpricedCalls != 1 {
		t.Fatalf("session groups = %+v", bySession)
	}

	// Time window excludes the third call; session filter narrows further.
	byModel, err = st.AggregateModelCalls(ctx, AggregateQuery{
		GroupBy: "model",
		From:    base,
		To:      base.Add(30 * time.Second),
	})
	if err != nil {
		t.Fatalf("AggregateModelCalls window: %v", err)
	}
	if len(byModel) != 1 || byModel[0].Key != "model-a" || byModel[0].ModelCalls != 1 {
		t.Fatalf("window groups = %+v", byModel)
	}
	byModel, err = st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "model", SessionID: "session-2"})
	if err != nil {
		t.Fatalf("AggregateModelCalls session filter: %v", err)
	}
	if len(byModel) != 1 || byModel[0].Key != "model-b" {
		t.Fatalf("session filter groups = %+v", byModel)
	}

	if _, err := st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "tool"}); err == nil {
		t.Fatal("AggregateModelCalls accepted an unsupported group by")
	}
}

func TestDeleteTelemetryBefore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	cutoff := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)

	oldCall := newModelCall("old-call", "turn-old", "session-1", "compose", "m", cutoff.Add(-time.Hour))
	newCall := newModelCall("new-call", "turn-new", "session-1", "compose", "m", cutoff.Add(time.Hour))
	oldSpan := newSpan("old-span", "trace-old", "turn-old", "session-1", "turn", cutoff.Add(-time.Hour))
	newSpan := newSpan("new-span", "trace-new", "turn-new", "session-1", "turn", cutoff.Add(time.Hour))
	if err := st.SaveTelemetry(ctx, []ModelCall{oldCall, newCall}, []Span{oldSpan, newSpan}); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	calls, spans, err := st.DeleteTelemetryBefore(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteTelemetryBefore: %v", err)
	}
	if calls != 1 || spans != 1 {
		t.Fatalf("deleted = (%d, %d), want (1, 1)", calls, spans)
	}
	if remaining, err := st.ListModelCallsBySession(ctx, "session-1"); err != nil || len(remaining) != 1 || remaining[0].ID != "new-call" {
		t.Fatalf("remaining calls = %+v, err = %v", remaining, err)
	}
	if _, _, err := st.DeleteTelemetryBefore(ctx, time.Time{}); err == nil {
		t.Fatal("DeleteTelemetryBefore accepted a zero cutoff")
	}
}

func TestSumModelCallUsageWindow(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	inWindow := newModelCall("in-1", "turn-1", "session-1", "compose", "m", base)
	priced := newModelCall("in-2", "turn-1", "session-1", "compose", "m", base.Add(time.Minute))
	unpriced := newModelCall("un-1", "turn-2", "session-1", "compose", "m", base.Add(2*time.Minute))
	unpriced.CostMicros = nil
	unpriced.Currency = ""
	unpriced.PriceVersion = ""
	outside := newModelCall("out-1", "turn-3", "session-1", "compose", "m", base.Add(10*time.Minute))
	if err := st.SaveTelemetry(ctx, []ModelCall{inWindow, priced, unpriced, outside}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	// Zero from/to means unbounded.
	all, err := st.SumModelCallUsage(ctx, SumQuery{})
	if err != nil {
		t.Fatalf("SumModelCallUsage unbounded: %v", err)
	}
	if all.TotalTokens != 4400 || all.ModelCalls != 4 {
		t.Fatalf("unbounded row = %+v", all)
	}

	// The window is [from, to): calls started exactly at `to` are excluded.
	from := base.Add(-time.Minute)
	to := base.Add(5 * time.Minute)
	window, err := st.SumModelCallUsage(ctx, SumQuery{From: from, To: to})
	if err != nil {
		t.Fatalf("SumModelCallUsage window: %v", err)
	}
	// in-1 (1100) + in-2 (1100) + un-1 (1100); unpriced counts tokens but 0 cost.
	if window.TotalTokens != 3300 || window.ModelCalls != 3 {
		t.Fatalf("window row = %+v, want 3 calls / 3300 tokens", window)
	}
	if window.CostMicros != 320 {
		t.Fatalf("window cost = %d, want 320 (unpriced counts as zero)", window.CostMicros)
	}

	// A window between the batch and the "outside" call sees nothing.
	empty, err := st.SumModelCallUsage(ctx, SumQuery{From: to, To: base.Add(9 * time.Minute)})
	if err != nil {
		t.Fatalf("SumModelCallUsage empty window: %v", err)
	}
	if empty.TotalTokens != 0 || empty.CostMicros != 0 || empty.ModelCalls != 0 {
		t.Fatalf("empty window row = %+v, want zero values", empty)
	}

	// A single call in the window sums to its own row.
	single, err := st.SumModelCallUsage(ctx, SumQuery{From: base.Add(30 * time.Second), To: base.Add(90 * time.Second)})
	if err != nil {
		t.Fatalf("SumModelCallUsage single: %v", err)
	}
	if single.TotalTokens != 1100 || single.CostMicros != 160 || single.ModelCalls != 1 {
		t.Fatalf("single row = %+v, want one 1100-token priced call", single)
	}
}

func TestUsageFiltersByUser(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	a := newModelCall("a-1", "turn-a", "session-a", "compose", "m", base)
	a.UserID = "user-a"
	b := newModelCall("b-1", "turn-b", "session-b", "compose", "m", base.Add(time.Second))
	b.UserID = "user-b"
	if err := st.SaveTelemetry(ctx, []ModelCall{a, b}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	for _, tc := range []struct {
		user string
		want int64
	}{
		{"user-a", 1},
		{"user-b", 1},
		{"user-c", 0},
		{"", 2}, // an empty filter means all users
	} {
		sum, err := st.SumModelCallUsage(ctx, SumQuery{UserID: tc.user})
		if err != nil {
			t.Fatalf("SumModelCallUsage(%q): %v", tc.user, err)
		}
		if sum.ModelCalls != tc.want {
			t.Fatalf("SumModelCallUsage(%q) calls = %d, want %d", tc.user, sum.ModelCalls, tc.want)
		}
		rows, err := st.AggregateModelCalls(ctx, AggregateQuery{GroupBy: "model", UserID: tc.user})
		if err != nil {
			t.Fatalf("AggregateModelCalls(%q): %v", tc.user, err)
		}
		var calls int64
		for _, row := range rows {
			calls += row.ModelCalls
		}
		if calls != tc.want {
			t.Fatalf("AggregateModelCalls(%q) calls = %d, want %d", tc.user, calls, tc.want)
		}
	}
}

func TestOpenBackfillsModelCallUserID(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "agent.db")

	st, err := Open(path, time.Second)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// A pre-P9 row only knew its session; reopening must fill user_id.
	legacy := newModelCall("legacy-1", "turn-1", session.ID, "compose", "m", time.Now().UTC())
	legacy.UserID = ""
	if err := st.SaveTelemetry(ctx, []ModelCall{legacy}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path, time.Second)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	got, err := reopened.SumModelCallUsage(ctx, SumQuery{UserID: "user-1"})
	if err != nil {
		t.Fatalf("SumModelCallUsage: %v", err)
	}
	if got.ModelCalls != 1 {
		t.Fatalf("backfilled calls = %d, want 1", got.ModelCalls)
	}
}

// TestUsageWindowUsesUTC guards the quota's daily window: started_at is stored
// as a UTC string and SQLite compares text byte-wise, so a local-time window
// would miss rows written with an offset (and the quota would never trip).
func TestUsageWindowUsesUTC(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	zone := time.FixedZone("UTC+8", 8*60*60)
	// Production writes in UTC: 01:00 local on Jan 2 is 17:00 UTC on Jan 1, the
	// same instant but an earlier date string. A local-time window would compare
	// as a later date and miss it.
	started := time.Date(2026, 1, 2, 1, 0, 0, 0, zone).UTC()
	if err := st.SaveTelemetry(ctx, []ModelCall{newModelCall("call-1", "turn-1", "session-1", "compose", "m", started)}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	dayStart := time.Date(2026, 1, 2, 0, 0, 0, 0, zone)
	got, err := st.SumModelCallUsage(ctx, SumQuery{From: dayStart, To: dayStart.Add(24 * time.Hour)})
	if err != nil {
		t.Fatalf("SumModelCallUsage: %v", err)
	}
	if got.ModelCalls != 1 || got.TotalTokens != 1100 {
		t.Fatalf("local-day window = %+v, want the call recorded that day", got)
	}

	// The retention cutoff has the same problem: a local-time cutoff compares as
	// a later hour string and wrongly prunes a row still inside the window. 20:00
	// local on Jan 1 is 12:00 UTC, so the 17:00 UTC record is newer and must stay.
	cutoff := time.Date(2026, 1, 1, 20, 0, 0, 0, zone)
	if _, _, err := st.DeleteTelemetryBefore(ctx, cutoff); err != nil {
		t.Fatalf("DeleteTelemetryBefore: %v", err)
	}
	if remaining, err := st.ListModelCallsBySession(ctx, "session-1"); err != nil || len(remaining) != 1 {
		t.Fatalf("remaining calls = %+v, err = %v, want the call kept", remaining, err)
	}
}

// Retention and the quota read the same ledger: pruning expired model calls
// must shrink the unbounded window's usage, so the two features cannot drift.
func TestPruneShrinksQuotaWindowUsage(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-24 * time.Hour)

	old := newModelCall("old-1", "turn-old", "session-1", "compose", "m", cutoff.Add(-time.Hour))
	recent := newModelCall("new-1", "turn-new", "session-1", "compose", "m", now.Add(-time.Hour))
	if err := st.SaveTelemetry(ctx, []ModelCall{old, recent}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	before, err := st.SumModelCallUsage(ctx, SumQuery{})
	if err != nil {
		t.Fatalf("SumModelCallUsage before prune: %v", err)
	}
	if before.TotalTokens != 2200 || before.ModelCalls != 2 {
		t.Fatalf("before = %+v, want both calls", before)
	}

	deleted, _, err := st.DeleteTelemetryBefore(ctx, cutoff)
	if err != nil {
		t.Fatalf("DeleteTelemetryBefore: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}

	after, err := st.SumModelCallUsage(ctx, SumQuery{})
	if err != nil {
		t.Fatalf("SumModelCallUsage after prune: %v", err)
	}
	if after.TotalTokens != 1100 || after.ModelCalls != 1 {
		t.Fatalf("after = %+v, want only the recent call left", after)
	}
}

func TestTelemetrySurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/agent.db"
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	st, err := Open(path, time.Second)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := st.SaveTelemetry(ctx, []ModelCall{
		newModelCall("call-1", "turn-1", session.ID, "compose", "deepseek-flash", base),
	}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st, err = Open(path, time.Second)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.GetSession(ctx, session.ID); err != nil {
		t.Fatalf("session lost after reopen: %v", err)
	}
	calls, err := st.ListModelCallsByTurn(ctx, "turn-1")
	if err != nil || len(calls) != 1 {
		t.Fatalf("telemetry lost after reopen: %+v, %v", calls, err)
	}
	if !strings.HasPrefix(calls[0].TraceID, "trace-") {
		t.Fatalf("trace id = %q", calls[0].TraceID)
	}
}

func TestOpenMigratesTelemetryTablesIntoAnExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/legacy.db"

	st, err := Open(path, time.Second)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	session, err := st.CreateSession(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Simulate a database created before P2: telemetry tables absent.
	for _, table := range []string{"model_calls", "spans"} {
		if err := st.db.Exec("DROP TABLE " + table).Error; err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st, err = Open(path, time.Second)
	if err != nil {
		t.Fatalf("reopen legacy database: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.GetSession(ctx, session.ID); err != nil {
		t.Fatalf("session lost on migration: %v", err)
	}
	if err := st.SaveTelemetry(ctx, []ModelCall{
		newModelCall("call-1", "turn-1", session.ID, "compose", "m", time.Now().UTC()),
	}, nil); err != nil {
		t.Fatalf("SaveTelemetry after migration: %v", err)
	}
}

func TestSaveTelemetryNormalizesSpanAttributes(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	span := newSpan("span-1", "trace-1", "turn-1", "session-1", "turn", base)
	span.Attributes = "  "
	if err := st.SaveTelemetry(ctx, nil, []Span{span}); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	stored, err := st.ListSpansByTrace(ctx, "trace-1")
	if err != nil || len(stored) != 1 {
		t.Fatalf("ListSpansByTrace = %+v, %v", stored, err)
	}
	if stored[0].Attributes != "{}" {
		t.Fatalf("attributes = %q, want {}", stored[0].Attributes)
	}

	invalid := newSpan("span-2", "trace-2", "turn-1", "session-1", "turn", base)
	invalid.Attributes = "{not json"
	if err := st.SaveTelemetry(ctx, nil, []Span{invalid}); err == nil {
		t.Fatal("SaveTelemetry accepted invalid JSON attributes")
	}
}

func TestSaveTelemetryKeepsRecordsWithMissingOptionalFields(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// A missing agent or status must not throw away an otherwise usable record:
	// telemetry is best-effort and must never lose the whole turn's data.
	call := newModelCall("call-1", "turn-1", "session-1", "", "", base)
	call.Status = ""
	if err := st.SaveTelemetry(ctx, []ModelCall{call}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
	calls, err := st.ListModelCallsByTurn(ctx, "turn-1")
	if err != nil || len(calls) != 1 {
		t.Fatalf("ListModelCallsByTurn = %+v, %v", calls, err)
	}
}

func TestListModelCallsByMessageIDs(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	first := newModelCall("call-1", "turn-1", "session-1", "compose", "m", base)
	first.MessageID = strPtr("message-1")
	second := newModelCall("call-2", "turn-1", "session-1", "repo_analyzer", "m", base.Add(time.Second))
	second.MessageID = strPtr("message-1")
	third := newModelCall("call-3", "turn-2", "session-1", "compose", "m", base.Add(2*time.Second))
	third.MessageID = strPtr("message-2")
	orphan := newModelCall("call-4", "turn-3", "session-1", "compose", "m", base.Add(3*time.Second))
	if err := st.SaveTelemetry(ctx, []ModelCall{first, second, third, orphan}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	grouped, err := st.ListModelCallsByMessageIDs(ctx, []string{"message-1", "message-2", " ", "missing"})
	if err != nil {
		t.Fatalf("ListModelCallsByMessageIDs: %v", err)
	}
	if len(grouped) != 2 {
		t.Fatalf("groups = %+v, want two messages", grouped)
	}
	if got := grouped["message-1"]; len(got) != 2 || got[0].ID != "call-1" || got[1].ID != "call-2" {
		t.Fatalf("message-1 calls = %+v", got)
	}
	if got := grouped["message-2"]; len(got) != 1 || got[0].ID != "call-3" {
		t.Fatalf("message-2 calls = %+v", got)
	}

	empty, err := st.ListModelCallsByMessageIDs(ctx, nil)
	if err != nil {
		t.Fatalf("ListModelCallsByMessageIDs nil: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("nil ids = %+v, want empty map", empty)
	}
}

func TestListTracesBySession(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// turn-1 ran twice (interrupted, then resumed): two traces, one turn id.
	first := newModelCall("call-1", "turn-1", "session-1", "compose", "m", base)
	first.TraceID = "trace-a"
	second := newModelCall("call-2", "turn-1", "session-1", "compose", "m", base.Add(2*time.Minute))
	second.TraceID = "trace-b"
	other := newModelCall("call-3", "turn-2", "session-1", "compose", "m", base.Add(time.Minute))
	other.TraceID = "trace-c"
	other.CostMicros = nil
	other.Currency = ""
	elsewhere := newModelCall("call-4", "turn-3", "session-2", "compose", "m", base)
	elsewhere.TraceID = "trace-d"
	if err := st.SaveTelemetry(ctx, []ModelCall{first, second, other, elsewhere}, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}

	rootA := newSpan("span-a", "trace-a", "turn-1", "session-1", "turn", base)
	rootA.DurationMS = 900
	childA := newSpan("span-a-child", "trace-a", "turn-1", "session-1", "model.call", base)
	childA.ParentSpanID = strPtr("span-a")
	rootB := newSpan("span-b", "trace-b", "turn-1", "session-1", "turn", base.Add(2*time.Minute))
	rootC := newSpan("span-c", "trace-c", "turn-2", "session-1", "turn", base.Add(time.Minute))
	rootC.Status = "error"
	rootD := newSpan("span-d", "trace-d", "turn-3", "session-2", "turn", base)
	if err := st.SaveTelemetry(ctx, nil, []Span{rootA, childA, rootB, rootC, rootD}); err != nil {
		t.Fatalf("SaveTelemetry spans: %v", err)
	}

	traces, err := st.ListTracesBySession(ctx, "session-1", 10)
	if err != nil {
		t.Fatalf("ListTracesBySession: %v", err)
	}
	if len(traces) != 3 {
		t.Fatalf("traces = %+v, want three roots of session-1", traces)
	}
	// Newest first.
	if traces[0].TraceID != "trace-b" || traces[1].TraceID != "trace-c" || traces[2].TraceID != "trace-a" {
		t.Fatalf("order = %+v, want trace-b, trace-c, trace-a", traces)
	}
	if traces[0].TurnID != "turn-1" || traces[2].TurnID != "turn-1" {
		t.Fatalf("turn ids = %+v, want turn-1 on both segments", traces)
	}
	if traces[2].DurationMS != 900 || !traces[2].EndedAt.Equal(base.Add(900*time.Millisecond)) {
		t.Fatalf("trace-a envelope = %+v", traces[2])
	}
	if traces[2].CostMicros != 160 || traces[2].UnpricedCalls != 0 || traces[2].Currency != "CNY" {
		t.Fatalf("trace-a cost = %+v", traces[2])
	}
	if traces[1].UnpricedCalls != 1 || traces[1].CostMicros != 0 || traces[1].Status != "error" {
		t.Fatalf("trace-c = %+v, want one unpriced call and error status", traces[1])
	}

	limited, err := st.ListTracesBySession(ctx, "session-1", 1)
	if err != nil {
		t.Fatalf("ListTracesBySession limit: %v", err)
	}
	if len(limited) != 1 || limited[0].TraceID != "trace-b" {
		t.Fatalf("limited = %+v, want the newest trace only", limited)
	}

	if _, err := st.ListTracesBySession(ctx, " ", 10); err == nil {
		t.Fatal("ListTracesBySession accepted an empty session id")
	}
	if _, err := st.ListTracesBySession(ctx, "session-1", 0); err == nil {
		t.Fatal("ListTracesBySession accepted a non-positive limit")
	}
}
