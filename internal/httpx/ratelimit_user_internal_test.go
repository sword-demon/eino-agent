package httpx

import "testing"

func TestUserLimitsInheritPerClientSettings(t *testing.T) {
	cases := []struct {
		name      string
		opts      RateLimitOptions
		wantRPS   float64
		wantBurst int
	}{
		{
			name:      "inherit both",
			opts:      RateLimitOptions{RPS: 20, Burst: 40},
			wantRPS:   20,
			wantBurst: 40,
		},
		{
			name:      "override both",
			opts:      RateLimitOptions{RPS: 20, Burst: 40, UserRPS: 1, UserBurst: 2},
			wantRPS:   1,
			wantBurst: 2,
		},
		{
			name:      "inherit burst only",
			opts:      RateLimitOptions{RPS: 20, Burst: 40, UserRPS: 5},
			wantRPS:   5,
			wantBurst: 40,
		},
		{
			name:      "inherit rps only",
			opts:      RateLimitOptions{RPS: 20, Burst: 40, UserBurst: 7},
			wantRPS:   20,
			wantBurst: 7,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rps, burst := tc.opts.userLimits()
			if rps != tc.wantRPS || burst != tc.wantBurst {
				t.Fatalf("userLimits() = %v/%d, want %v/%d", rps, burst, tc.wantRPS, tc.wantBurst)
			}
		})
	}
}

// A deployment without authentication never installs the user bucket, so the
// updater holds a nil user limiter. Reloading rate-limit settings must still
// work (and must not panic) in that default setup.
func TestRateLimitUpdaterSkipsMissingUserBucket(t *testing.T) {
	ip := newAtomicLimiter(1, 1)
	updater := &rateLimitUpdaterImpl{ip: ip}

	// Would panic on a nil receiver before the guard.
	updater.Replace(RateLimitOptions{Enabled: true, RPS: 50, Burst: 60, UserRPS: 5, UserBurst: 6})

	allowed, _ := updater.ip.p.Load().allow("client")
	if !allowed {
		t.Fatal("replaced limiter should allow the first request")
	}
	if got := updater.ip.p.Load().rate; got != 50 {
		t.Fatalf("ip limiter rate = %v, want 50", got)
	}
}

func TestRateLimitUpdaterReplacesBothBuckets(t *testing.T) {
	updater := &rateLimitUpdaterImpl{
		ip:   newAtomicLimiter(1, 1),
		user: newAtomicLimiter(1, 1),
	}
	updater.Replace(RateLimitOptions{Enabled: true, RPS: 30, Burst: 40, UserRPS: 0, UserBurst: 2})

	ipLimiter := updater.ip.p.Load()
	if ipLimiter.rate != 30 || ipLimiter.burst != 40 {
		t.Fatalf("ip limiter = %v/%v, want 30/40", ipLimiter.rate, ipLimiter.burst)
	}
	// UserRPS 0 inherits RPS; UserBurst is an explicit override.
	userLimiter := updater.user.p.Load()
	if userLimiter.rate != 30 || userLimiter.burst != 2 {
		t.Fatalf("user limiter = %v/%v, want 30/2", userLimiter.rate, userLimiter.burst)
	}
}
