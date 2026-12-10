package httpx

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/dto"
	"eino-agent/internal/telemetry"
)

// RateLimitOptions configures the two token buckets in front of the API: one
// per client IP, and one per authenticated user. A zero value keeps the limiter
// disabled, which is what tests and embedded uses get unless they opt in.
type RateLimitOptions struct {
	Enabled bool
	RPS     float64
	Burst   int
	// UserRPS and UserBurst size the per-user bucket. Zero inherits RPS and
	// Burst field by field (see userLimits), so a deployment that configures
	// nothing gets one rate for both layers.
	UserRPS   float64
	UserBurst int
}

const (
	// rateLimitSweepInterval bounds how often idle buckets are collected.
	rateLimitSweepInterval = time.Minute
	// rateLimitIdleTTL is how long a fully refilled bucket may stay unused
	// before it is dropped. A new bucket starts full, so dropping it is
	// behaviour-preserving.
	rateLimitIdleTTL = 10 * time.Minute
)

// userLimits resolves the per-user bucket size, inheriting the per-client
// setting field by field. Configuration validation already guarantees a
// positive RPS and Burst whenever the limiter is enabled.
func (o RateLimitOptions) userLimits() (rps float64, burst int) {
	rps, burst = o.RPS, o.Burst
	if o.UserRPS > 0 {
		rps = o.UserRPS
	}
	if o.UserBurst > 0 {
		burst = o.UserBurst
	}
	return rps, burst
}

type tokenBucket struct {
	tokens   float64
	last     time.Time
	lastSeen time.Time
}

// tokenBucketLimiter keeps one bucket per key. All methods are safe for
// concurrent use.
type tokenBucketLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*tokenBucket
	rate      float64
	burst     float64
	now       func() time.Time
	lastSweep time.Time
}

// atomicLimiter wraps tokenBucketLimiter behind an atomic pointer so the
// limiter can be replaced at runtime (e.g. on config hot-reload) without
// taking a lock on the hot path. When replaced, in-flight requests finish
// against the old limiter and all per-key token counts reset, which matches
// the restart semantics documented in the README.
type atomicLimiter struct {
	p atomic.Pointer[tokenBucketLimiter]
}

func newAtomicLimiter(rps float64, burst int) *atomicLimiter {
	a := &atomicLimiter{}
	a.p.Store(newTokenBucketLimiter(rps, burst))
	return a
}

// replace atomically swaps in a fresh limiter with the given parameters.
func (a *atomicLimiter) replace(rps float64, burst int) {
	a.p.Store(newTokenBucketLimiter(rps, burst))
}

// RateLimitUpdater is the interface exposed by NewRouter that allows the hot-
// reload path in main.go to update both limiters without touching their
// internal implementation.
type RateLimitUpdater interface {
	Replace(opts RateLimitOptions)
}

type rateLimitUpdaterImpl struct {
	ip   *atomicLimiter
	user *atomicLimiter
}

// Replace swaps in fresh limiters for the layers that are actually installed.
// The user bucket only exists when authentication is enabled, so a deployment
// running without auth has a nil user limiter; skipping it keeps a config
// reload from panicking on that (default) setup.
func (u *rateLimitUpdaterImpl) Replace(opts RateLimitOptions) {
	if u.ip != nil {
		u.ip.replace(opts.RPS, opts.Burst)
	}
	if u.user != nil {
		rps, burst := opts.userLimits()
		u.user.replace(rps, burst)
	}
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

// allow consumes one token from the key's bucket. When the bucket is empty it
// reports how long the caller should wait for the next token.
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

// rateLimitKeyFunc names the bucket a request belongs to. ok=false means the
// request is not billed at all.
type rateLimitKeyFunc func(*gin.Context) (key string, ok bool)

// rateLimitMiddleware applies the token bucket per client IP. It runs before
// authentication, so unauthenticated traffic is capped as well (ADR-0009 D4).
// Health checks and CORS preflights are not billed so probes and browsers
// cannot exhaust a caller's budget.
func rateLimitMiddleware(a *atomicLimiter, recorder *telemetry.Recorder) gin.HandlerFunc {
	return newRateLimitMiddleware(telemetry.RateLimitScopeIP, a, recorder, ipBucketKey)
}

// userRateLimitMiddleware applies a second, independent token bucket per
// authenticated subject. It runs after authentication, so a request carries
// auth_user_id here; without one (public routes, preflights, auth disabled) it
// is skipped rather than billed to a shared bucket.
//
// One authenticated request therefore consumes two tokens: one from its client
// IP bucket and one from its own user bucket. Neither layer substitutes for the
// other.
func userRateLimitMiddleware(a *atomicLimiter, recorder *telemetry.Recorder) gin.HandlerFunc {
	return newRateLimitMiddleware(telemetry.RateLimitScopeUser, a, recorder, userBucketKey)
}

func newRateLimitMiddleware(scope string, a *atomicLimiter, recorder *telemetry.Recorder, keyFunc rateLimitKeyFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions || c.Request.URL.Path == "/healthz" {
			c.Next()
			return
		}
		key, ok := keyFunc(c)
		if !ok {
			c.Next()
			return
		}
		if allowed, retryAfter := a.p.Load().allow(key); !allowed {
			recorder.RecordRateLimited(c.Request.Context(), scope)
			rejectRateLimited(c, retryAfter)
			return
		}
		c.Next()
	}
}

// rejectRateLimited writes the throttling envelope. Both layers answer
// identically — HTTP 200 with code=429, one message, and Retry-After — so
// clients need a single backoff rule; rate_limit_rejected_total tells operators
// which layer rejected.
func rejectRateLimited(c *gin.Context, retryAfter time.Duration) {
	c.Header("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
	c.AbortWithStatusJSON(http.StatusOK, dto.Error(dto.CodeTooManyRequests, "rate limit exceeded", traceID(c)))
}

// ipBucketKey uses the transport peer, not X-Forwarded-For, because the server
// does not run behind a trusted proxy in P1 and clients can forge that header.
func ipBucketKey(c *gin.Context) (string, bool) {
	return clientKey(c.Request), true
}

// userBucketKey reads the identity the auth middleware stored. It deliberately
// does not use requestUserID: that falls back to the demo user, which would
// collapse every unauthenticated caller into one bucket.
func userBucketKey(c *gin.Context) (string, bool) {
	value, ok := c.Get(authUserKey)
	if !ok {
		return "", false
	}
	userID, _ := value.(string)
	if userID == "" {
		return "", false
	}
	return userID, true
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
