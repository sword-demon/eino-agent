package store

// Property regression test for UTC time-window queries
// (fix: compare telemetry time windows in UTC).
//
// Invariant: SumModelCallUsage must count a record if and only if its
// StartedAt (stored as UTC) falls inside [From, To).  The From/To passed by
// callers may carry any UTC offset; the query must normalise them before
// comparison so a record that is inside the window is never missed.

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// TestSumModelCallUsageUTCProperty: for 200 random (started, windowFrom,
// windowTo, offset) combinations, the query result must agree with a manual
// UTC comparison.
func TestSumModelCallUsageUTCProperty(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(42))

	// Fixed offsets to exercise: UTC, UTC+5:30, UTC-8, UTC+12, UTC+8.
	offsets := []int{0, 5*60 + 30, -8 * 60, 12 * 60, 8 * 60}

	const iters = 200
	for iter := 0; iter < iters; iter++ {
		st := openTestStore(t)

		// Random base time in UTC.
		baseUTC := time.Date(2026, 1, 1+rng.Intn(28), rng.Intn(24), rng.Intn(60), 0, 0, time.UTC)

		// Random offset in minutes (from our fixed list).
		offsetMin := offsets[rng.Intn(len(offsets))]
		loc := time.FixedZone(fmt.Sprintf("off%+d", offsetMin), offsetMin*60)

		// Record is stored using the value already in UTC (as production does).
		startedUTC := baseUTC

		// Window expressed in the local zone: covers some hours around the record.
		winFromLocal := baseUTC.Add(-time.Duration(rng.Intn(120)) * time.Minute).In(loc)
		winToLocal := baseUTC.Add(time.Duration(1+rng.Intn(120)) * time.Minute).In(loc)

		// Ground truth: is startedUTC inside [winFrom.UTC(), winTo.UTC())?
		expectedIn := !startedUTC.Before(winFromLocal.UTC()) && startedUTC.Before(winToLocal.UTC())

		id := fmt.Sprintf("prop-call-%d", iter)
		if err := st.SaveTelemetry(ctx, []ModelCall{
			newModelCall(id, "turn-p", "session-p", "agent", "m", startedUTC),
		}, nil); err != nil {
			t.Fatalf("iter %d: SaveTelemetry: %v", iter, err)
		}

		totals, err := st.SumModelCallUsage(ctx, SumQuery{From: winFromLocal, To: winToLocal})
		if err != nil {
			t.Fatalf("iter %d: SumModelCallUsage: %v", iter, err)
		}

		gotIn := totals.ModelCalls == 1
		if gotIn != expectedIn {
			t.Errorf("iter %d: started=%v windowFrom=%v windowTo=%v: gotIn=%v wantIn=%v (offset=%+d min)",
				iter, startedUTC, winFromLocal, winToLocal, gotIn, expectedIn, offsetMin)
		}
	}
}
