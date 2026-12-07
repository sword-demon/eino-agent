package httpx

import (
	"testing"
	"time"
)

func TestTokenBucketAllowsBurstThenRefills(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newTokenBucketLimiter(2, 3)
	limiter.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if ok, _ := limiter.allow("client"); !ok {
			t.Fatalf("request %d rejected within burst", i+1)
		}
	}

	ok, retryAfter := limiter.allow("client")
	if ok {
		t.Fatal("request beyond burst was allowed")
	}
	if retryAfter != time.Second {
		t.Fatalf("retry after = %v, want 1s", retryAfter)
	}

	now = now.Add(500 * time.Millisecond)
	if ok, _ := limiter.allow("client"); !ok {
		t.Fatal("request after refill was rejected")
	}
	if ok, _ := limiter.allow("client"); ok {
		t.Fatal("a single refill granted more than one token")
	}

	now = now.Add(2 * time.Second)
	for i := 0; i < 3; i++ {
		if ok, _ := limiter.allow("client"); !ok {
			t.Fatalf("request %d after full refill was rejected", i+1)
		}
	}
	if ok, _ := limiter.allow("client"); ok {
		t.Fatal("bucket exceeded its burst after refill")
	}
}

func TestTokenBucketIsolatesClients(t *testing.T) {
	limiter := newTokenBucketLimiter(1, 1)

	if ok, _ := limiter.allow("a"); !ok {
		t.Fatal("first request from a rejected")
	}
	if ok, _ := limiter.allow("a"); ok {
		t.Fatal("second request from a was allowed")
	}
	if ok, _ := limiter.allow("b"); !ok {
		t.Fatal("first request from b was rejected by a's bucket")
	}
}

func TestTokenBucketRetryMatchesRefillRate(t *testing.T) {
	limiter := newTokenBucketLimiter(0.5, 1)
	if ok, _ := limiter.allow("client"); !ok {
		t.Fatal("first request rejected")
	}
	ok, retryAfter := limiter.allow("client")
	if ok {
		t.Fatal("request beyond burst was allowed")
	}
	if retryAfter != 2*time.Second {
		t.Fatalf("retry after = %v, want 2s", retryAfter)
	}
}

func TestTokenBucketSweepsIdleFullBuckets(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newTokenBucketLimiter(1, 1)
	limiter.now = func() time.Time { return now }
	limiter.lastSweep = now

	if ok, _ := limiter.allow("idle"); !ok {
		t.Fatal("first request rejected")
	}
	now = now.Add(rateLimitIdleTTL + rateLimitSweepInterval)
	if ok, _ := limiter.allow("active"); !ok {
		t.Fatal("request from a new client rejected")
	}

	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if _, exists := limiter.buckets["idle"]; exists {
		t.Fatal("idle refilled bucket was not swept")
	}
	if _, exists := limiter.buckets["active"]; !exists {
		t.Fatal("active bucket was swept")
	}
}
