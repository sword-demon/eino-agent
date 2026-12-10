package httpx

// Property regression tests for the token-bucket rate limiter.
//
// Guards the fix: Retry-After must always be ≥ 1 s and an integer number of
// seconds (the HTTP header is expressed in whole seconds).

import (
	"testing"
	"time"
)

// TestRetryAfterIsAtLeastOneSecond: when the bucket is exhausted, every
// allow call must return false with retryAfter ≥ 1s.
func TestRetryAfterIsAtLeastOneSecond(t *testing.T) {
	// Use a range of rates and burst sizes, including very high rates where
	// the computed wait could otherwise round down below 1 s.
	cases := []struct {
		rps   float64
		burst int
	}{
		{0.1, 1},
		{0.5, 1},
		{1, 1},
		{2, 1},
		{10, 1},
		{100, 1},
		{1000, 1},
		{1, 5},
		{5, 3},
	}

	for _, tc := range cases {
		tc := tc
		now := time.Unix(1_700_000_000, 0)
		limiter := newTokenBucketLimiter(tc.rps, tc.burst)
		limiter.now = func() time.Time { return now }

		// Drain the burst.
		for i := 0; i < tc.burst; i++ {
			ok, _ := limiter.allow("key")
			if !ok {
				t.Fatalf("rps=%.1f burst=%d: request %d rejected within burst", tc.rps, tc.burst, i)
			}
		}

		// Next call must be rejected with retryAfter ≥ 1s.
		ok, retryAfter := limiter.allow("key")
		if ok {
			t.Errorf("rps=%.1f burst=%d: request beyond burst was allowed", tc.rps, tc.burst)
			continue
		}
		if retryAfter < time.Second {
			t.Errorf("rps=%.1f burst=%d: retryAfter=%v < 1s", tc.rps, tc.burst, retryAfter)
		}
	}
}

// TestRetryAfterIsWholeSeconds: retryAfter returned by allow must always be
// an integer number of seconds (no sub-second remainder).
func TestRetryAfterIsWholeSeconds(t *testing.T) {
	cases := []struct {
		rps   float64
		burst int
		// advanceMs is added to now after draining the burst, to test partial
		// refill states that expose fractional tokens.
		advanceMs []int
	}{
		{1, 1, []int{0, 100, 250, 333, 499, 501, 750, 999}},
		{2, 1, []int{0, 100, 250, 400}},
		{0.5, 1, []int{0, 500, 999, 1500}},
		{10, 1, []int{0, 10, 50, 99}},
	}

	for _, tc := range cases {
		tc := tc
		for _, ms := range tc.advanceMs {
			base := time.Unix(1_700_000_000, 0)
			limiter := newTokenBucketLimiter(tc.rps, tc.burst)
			current := base
			limiter.now = func() time.Time { return current }

			// Drain.
			for i := 0; i < tc.burst; i++ {
				limiter.allow("key") //nolint:errcheck
			}

			// Advance time slightly (partial refill).
			current = base.Add(time.Duration(ms) * time.Millisecond)

			ok, retryAfter := limiter.allow("key")
			if ok {
				continue // bucket refilled enough — not interesting here
			}

			if retryAfter%time.Second != 0 {
				t.Errorf("rps=%.1f burst=%d advance=%dms: retryAfter=%v is not a whole second",
					tc.rps, tc.burst, ms, retryAfter)
			}
			if retryAfter < time.Second {
				t.Errorf("rps=%.1f burst=%d advance=%dms: retryAfter=%v < 1s",
					tc.rps, tc.burst, ms, retryAfter)
			}
		}
	}
}

// TestTokensNeverExceedBurst: after any sequence of allow calls and time
// advances, the token count must never exceed burst.
func TestTokensNeverExceedBurst(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const rps = 2.0
	const burst = 5
	limiter := newTokenBucketLimiter(rps, burst)
	limiter.now = func() time.Time { return now }

	// Mix of time advances and allow calls; check after each step.
	steps := []struct {
		advanceMs int
		calls     int
	}{
		{0, 3},
		{100, 2},
		{500, 1},
		{2000, 10}, // large refill — tokens must not exceed burst
		{0, 1},
		{10000, 0}, // very long pause
	}

	for _, s := range steps {
		now = now.Add(time.Duration(s.advanceMs) * time.Millisecond)
		for i := 0; i < s.calls; i++ {
			limiter.allow("k")
		}
		// Inspect directly.
		limiter.mu.Lock()
		b := limiter.buckets["k"]
		if b != nil && b.tokens > limiter.burst+1e-9 {
			t.Errorf("tokens %.6f > burst %.6f after advance=%dms calls=%d",
				b.tokens, limiter.burst, s.advanceMs, s.calls)
		}
		limiter.mu.Unlock()
	}
}
