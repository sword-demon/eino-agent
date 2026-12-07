package httpx

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/dto"
)

// RateLimitOptions configures the per-client token bucket. A zero value keeps
// the limiter disabled, which is what tests and embedded uses get unless they
// opt in.
type RateLimitOptions struct {
	Enabled bool
	RPS     float64
	Burst   int
}

const (
	// rateLimitSweepInterval bounds how often idle buckets are collected.
	rateLimitSweepInterval = time.Minute
	// rateLimitIdleTTL is how long a fully refilled bucket may stay unused
	// before it is dropped. A new bucket starts full, so dropping it is
	// behaviour-preserving.
	rateLimitIdleTTL = 10 * time.Minute
)

type tokenBucket struct {
	tokens   float64
	last     time.Time
	lastSeen time.Time
}

// tokenBucketLimiter keeps one bucket per client key. All methods are safe for
// concurrent use.
type tokenBucketLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*tokenBucket
	rate      float64
	burst     float64
	now       func() time.Time
	lastSweep time.Time
}

func newTokenBucketLimiter(rps float64, burst int) *tokenBucketLimiter {
	limiter := &tokenBucketLimiter{
		buckets: make(map[string]*tokenBucket),
		rate:    rps,
		burst:   float64(burst),
		now:     time.Now,
	}
	limiter.lastSweep = limiter.now()
	return limiter
}

// allow consumes one token from the client's bucket. When the bucket is empty
// it reports how long the caller should wait for the next token.
func (l *tokenBucketLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if now.Sub(l.lastSweep) >= rateLimitSweepInterval {
		l.sweepLocked(now)
		l.lastSweep = now
	}

	bucket, ok := l.buckets[key]
	if !ok {
		bucket = &tokenBucket{tokens: l.burst, last: now, lastSeen: now}
		l.buckets[key] = bucket
	} else {
		if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
			bucket.tokens = math.Min(l.burst, bucket.tokens+elapsed*l.rate)
			bucket.last = now
		}
		bucket.lastSeen = now
	}

	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}

	// One token is missing; round up to whole seconds because Retry-After is
	// expressed in seconds.
	retryAfter := time.Duration(math.Ceil((1-bucket.tokens)/l.rate)) * time.Second
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	return false, retryAfter
}

func (l *tokenBucketLimiter) sweepLocked(now time.Time) {
	for key, bucket := range l.buckets {
		if now.Sub(bucket.lastSeen) < rateLimitIdleTTL {
			continue
		}
		refilled := math.Min(l.burst, bucket.tokens+now.Sub(bucket.last).Seconds()*l.rate)
		if refilled >= l.burst {
			delete(l.buckets, key)
		}
	}
}

// rateLimitMiddleware applies the token bucket per client IP. Health checks and
// CORS preflights are not billed so probes and browsers cannot exhaust a
// caller's budget.
func rateLimitMiddleware(opts RateLimitOptions) gin.HandlerFunc {
	limiter := newTokenBucketLimiter(opts.RPS, opts.Burst)
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/healthz" || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		ok, retryAfter := limiter.allow(clientKey(c.Request))
		if !ok {
			c.Header("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
			c.AbortWithStatusJSON(http.StatusOK, dto.Error(dto.CodeTooManyRequests, "rate limit exceeded", traceID(c)))
			return
		}
		c.Next()
	}
}

// clientKey uses the transport peer, not X-Forwarded-For, because the server
// does not run behind a trusted proxy in P1 and clients can forge that header.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
