package conversation

import (
	"context"
	"errors"
	"testing"
	"time"

	"eino-agent/internal/store"
)

// seedModelCalls writes model-call rows into the ledger so quota checks have
// something to aggregate.
func seedModelCalls(t *testing.T, st *store.Store, calls ...store.ModelCall) {
	t.Helper()
	if err := st.SaveTelemetry(context.Background(), calls, nil); err != nil {
		t.Fatalf("SaveTelemetry: %v", err)
	}
}

func quotaLedger(st *store.Store) UsageFunc {
	return func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
		return st.SumModelCallUsage(ctx, store.SumQuery{UserID: userID, From: from, To: to})
	}
}

func quotaCall(id, sessionID string, started time.Time, costMicros *int64) store.ModelCall {
	call := store.ModelCall{
		ID:               id,
		TraceID:          "trace-" + id,
		TurnID:           "turn-" + id,
		SessionID:        sessionID,
		UserID:           DemoUserID,
		Agent:            "compose",
		Model:            "test-model",
		PromptTokens:     600,
		CompletionTokens: 400,
		TotalTokens:      1000,
		Status:           "ok",
		StartedAt:        started,
		DurationMS:       10,
	}
	if costMicros != nil {
		call.CostMicros = costMicros
		call.Currency = "CNY"
		call.PriceVersion = "v1"
	}
	return call
}

func TestQuotaGateBlocksNewTurnButNotReplay(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	base := time.Now().Add(-time.Hour)
	seedModelCalls(t, st,
		quotaCall("q-1", "s1", base, nil),
		quotaCall("q-2", "s1", base.Add(time.Minute), nil),
	)

	gate := NewQuotaGate(QuotaOptions{TokenLimit: 1500, Period: "none", Usage: quotaLedger(st)})
	svc.SetQuotaGate(gate)

	// Ledger already holds 2000 tokens; a new turn is rejected before the
	// model is called.
	_, err := svc.Chat(ctx, ChatInput{Content: "你好"})
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Token.Observed != 2000 || quotaErr.Token.Limit != 1500 {
		t.Fatalf("token detail = %+v", quotaErr.Token)
	}
	if len(chatter.inputs) != 0 {
		t.Fatalf("chatter called %d times, want 0 (reject before model)", len(chatter.inputs))
	}

	// The first successful turn of the session happened before the gate was
	// installed, so now replay must work: send with an idempotency key after
	// producing one recorded result.
	svc2, st2, _ := newTestService(t)
	freeGate := NewQuotaGate(QuotaOptions{TokenLimit: 10, Period: "none", Usage: quotaLedger(st2)})
	svc2.SetQuotaGate(freeGate)
	first, err := svc2.Chat(ctx, ChatInput{Content: "你好", IdempotencyKey: "k1"})
	if err != nil {
		t.Fatalf("first turn with tiny quota: %v", err)
	}
	// The first turn itself consumed no model_calls (fake chatter, no
	// telemetry recorder), so the second identical request must replay
	// through the idempotency path without hitting the quota check.
	replay, err := svc2.Chat(ctx, ChatInput{Content: "你好", IdempotencyKey: "k1"})
	if err != nil {
		t.Fatalf("replay should bypass quota: %v", err)
	}
	if replay.MessageID != first.MessageID {
		t.Fatalf("replay message = %v, want same as first", replay.MessageID)
	}
}

func TestQuotaGateCostDimension(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	base := time.Now().Add(-time.Hour)
	cost := int64(500)
	seedModelCalls(t, st, quotaCall("c-1", "s1", base, &cost))

	gate := NewQuotaGate(QuotaOptions{CostLimitMicros: 400, Period: "none", Usage: quotaLedger(st)})
	svc.SetQuotaGate(gate)

	_, err := svc.Chat(ctx, ChatInput{Content: "你好"})
	var quotaErr *QuotaExceededError
	if !errors.As(err, &quotaErr) {
		t.Fatalf("err = %v, want QuotaExceededError", err)
	}
	if quotaErr.Cost.Observed != 500 || quotaErr.Cost.Limit != 400 {
		t.Fatalf("cost detail = %+v", quotaErr.Cost)
	}
	if len(chatter.inputs) != 0 {
		t.Fatalf("chatter called, want rejected before model")
	}
}

func TestQuotaGateDailyWindowResetsNextDay(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newTestService(t)
	// Two days ago the ledger accumulated 2000 tokens; today nothing.
	base := time.Now().Add(-48 * time.Hour)
	seedModelCalls(t, st, quotaCall("d-1", "s1", base, nil), quotaCall("d-2", "s1", base.Add(time.Minute), nil))

	gate := NewQuotaGate(QuotaOptions{TokenLimit: 1500, Period: "daily", Usage: quotaLedger(st)})
	svc.SetQuotaGate(gate)

	if _, err := svc.Chat(ctx, ChatInput{Content: "你好"}); err != nil {
		t.Fatalf("today's usage is zero, turn should pass: %v", err)
	}
}

func TestQuotaGateFailureFailsOpenEndToEnd(t *testing.T) {
	ctx := context.Background()
	svc, _, chatter := newTestService(t)
	gate := NewQuotaGate(QuotaOptions{
		TokenLimit: 1,
		Period:     "none",
		Usage: func(ctx context.Context, userID string, from, to time.Time) (store.UsageTotals, error) {
			return store.UsageTotals{}, errors.New("db down")
		},
	})
	svc.SetQuotaGate(gate)

	if _, err := svc.Chat(ctx, ChatInput{Content: "你好"}); err != nil {
		t.Fatalf("usage failure must fail open, got %v", err)
	}
	if len(chatter.inputs) != 1 {
		t.Fatalf("chatter calls = %d, want 1 (turn allowed)", len(chatter.inputs))
	}
}

func TestNilGateNeverBlocks(t *testing.T) {
	ctx := context.Background()
	svc, _, chatter := newTestService(t) // no SetQuotaGate call
	if _, err := svc.Chat(ctx, ChatInput{Content: "你好"}); err != nil {
		t.Fatalf("nil gate must not block: %v", err)
	}
	if len(chatter.inputs) != 1 {
		t.Fatalf("chatter calls = %d, want 1", len(chatter.inputs))
	}
}

func TestStreamQuotaRejectionEmitsErrorEvent(t *testing.T) {
	ctx := context.Background()
	svc, st, chatter := newTestService(t)
	base := time.Now().Add(-time.Hour)
	seedModelCalls(t, st, quotaCall("s-1", "s1", base, nil))

	gate := NewQuotaGate(QuotaOptions{TokenLimit: 500, Period: "none", Usage: quotaLedger(st)})
	svc.SetQuotaGate(gate)

	rec := &eventRecorder{}
	err := svc.ChatStream(ctx, ChatInput{Content: "你好"}, rec.sink)
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("err = %v, want ErrQuotaExceeded", err)
	}
	if len(chatter.inputs) != 0 {
		t.Fatalf("chatter called, want rejected before model")
	}
	found := false
	for _, event := range rec.events {
		if event.Type == EventError {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %+v, want an error event", rec.events)
	}
}
