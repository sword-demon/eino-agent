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
