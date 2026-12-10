package conversation

// Property tests for QuotaGate.window: adjacent daily windows must tile time
// without gaps or overlaps, and each window's length must equal one local
// calendar day (23h, 24h, or 25h for DST days).

import (
	"testing"
	"time"
)

// knownDSTZones exercises timezones that observe DST so transitions are hit
// if the random seed lands near a clock change.
var knownDSTZones = []string{
	"America/New_York",
	"America/Los_Angeles",
	"Australia/Sydney",
	"Europe/London",
}

func loadLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("timezone %q not available: %v", name, err)
	}
	return loc
}

// TestQuotaWindowDailyTilesTime checks that for 100 random instants in each
// DST zone, [from, to) has the right length and to == next day's from.
func TestQuotaWindowDailyTilesTime(t *testing.T) {
	// A daily gate needs a non-zero limit to pass the nil-guard; we only call
	// window directly so the value does not matter.
	gate := &QuotaGate{period: "daily"}

	// A broad sample of "random" offsets to exercise DST transitions:
	// step by irregular hours over three months from 2026-10-01.
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	for _, zoneName := range knownDSTZones {
		zoneName := zoneName
		t.Run(zoneName, func(t *testing.T) {
			loc := loadLocation(t, zoneName)

			for step := 0; step < 100; step++ {
				// Advance in irregular increments (prime hours) to hit clock changes.
				offset := time.Duration(step*23+step*step%7) * time.Hour
				nowUTC := base.Add(offset)
				now := nowUTC.In(loc)

				from, to, resetAt := gate.window(now)

				// window length must be one local calendar day.
				// DST days are 23 h or 25 h; non-DST are 24 h.
				length := to.Sub(from)
				if length < 23*time.Hour || length > 25*time.Hour {
					t.Errorf("zone %s step %d (now=%s): window length %v not in [23h,25h]",
						zoneName, step, now, length)
				}

				// resetAt must equal to.
				if resetAt == nil {
					t.Errorf("zone %s step %d: resetAt is nil for daily period", zoneName, step)
					continue
				}
				if !resetAt.Equal(to) {
					t.Errorf("zone %s step %d: resetAt=%v, want to=%v", zoneName, step, resetAt, to)
				}

				// to must equal the next day's from (seamless tiling).
				nextFrom, _, _ := gate.window(to.Add(time.Millisecond))
				if !nextFrom.Equal(to) {
					t.Errorf("zone %s step %d: to=%v but next day from=%v (gap or overlap)",
						zoneName, step, to, nextFrom)
				}
			}
		})
	}
}

// TestQuotaWindowNonDailyIsUnbounded verifies that non-daily periods return
// zero from/to and nil resetAt.
func TestQuotaWindowNonDailyIsUnbounded(t *testing.T) {
	gate := &QuotaGate{period: "none"}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	from, to, resetAt := gate.window(now)
	if !from.IsZero() || !to.IsZero() || resetAt != nil {
		t.Fatalf("non-daily window = (%v, %v, %v), want (zero, zero, nil)", from, to, resetAt)
	}
}
