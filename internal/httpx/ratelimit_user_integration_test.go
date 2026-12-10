package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
)

// userBucketOptions keeps the IP layer wide open so a test only trips the user
// layer. The user rate is 0.01 rps (same as e2e scenario K), so refilling one
// token takes 100s and a slow CI pause cannot turn an expected 429 into a 200.
func userBucketOptions(userBurst int) httpx.RateLimitOptions {
	return httpx.RateLimitOptions{
		Enabled:   true,
		RPS:       100,
		Burst:     100,
		UserRPS:   0.01,
		UserBurst: userBurst,
	}
}

func TestUserRateLimitIsolatesUsers(t *testing.T) {
	handler, _ := newAuthRouter(t, func(deps *httpx.Deps, _ *store.Store) {
		deps.RateLimit = userBucketOptions(1)
	})
	tokenA := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))
	tokenB := signAuthToken(t, authTestSecret, "user-b", time.Now().Add(time.Hour))

	if _, response := getAuthAPI(t, handler, "/api/sessions", tokenA); response.Code != 0 {
		t.Fatalf("user-a first request code = %d, want 0", response.Code)
	}

	rec, response := getAuthAPI(t, handler, "/api/sessions", tokenA)
	if response.Code != dto.CodeTooManyRequests {
		t.Fatalf("user-a second request code = %d, want %d", response.Code, dto.CodeTooManyRequests)
	}
	if retryAfter := rec.Header().Get("Retry-After"); retryAfter == "" {
		t.Fatal("missing Retry-After on a user-throttled response")
	}
	if response.Message != "rate limit exceeded" {
		t.Fatalf("message = %q, want rate limit exceeded", response.Message)
	}
	if response.TraceID == "" {
		t.Fatal("throttled response is missing trace_id")
	}

	// The IP bucket is wide open, so this 429 can only come from user-a's own
	// bucket; user-b must be unaffected.
	if _, response := getAuthAPI(t, handler, "/api/sessions", tokenB); response.Code != 0 {
		t.Fatalf("user-b code = %d, want 0", response.Code)
	}
}

func TestUserRateLimitSkippedWithoutAuth(t *testing.T) {
	handler, _ := newAuthRouter(t, func(deps *httpx.Deps, _ *store.Store) {
		deps.RateLimit = userBucketOptions(1)
		deps.Auth = nil
	})

	// Auth off means no auth_user_id, so no user bucket exists and every request
	// keeps the single-user demo behavior.
	for i := 0; i < 3; i++ {
		if _, response := getAuthAPI(t, handler, "/api/sessions", ""); response.Code != 0 {
			t.Fatalf("request %d code = %d, want 0", i+1, response.Code)
		}
	}
}

func TestUserRateLimitSkipsPublicPaths(t *testing.T) {
	handler, _ := newAuthRouter(t, func(deps *httpx.Deps, _ *store.Store) {
		deps.RateLimit = userBucketOptions(1)
	})

	for i := 0; i < 3; i++ {
		if rec := middlewareRequest(t, handler, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK {
			t.Fatalf("healthz request %d status = %d", i+1, rec.Code)
		}
		if rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", nil); rec.Code != http.StatusOK {
			t.Fatalf("version request %d status = %d", i+1, rec.Code)
		}
	}

	token := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))
	if _, response := getAuthAPI(t, handler, "/api/sessions", token); response.Code != 0 {
		t.Fatalf("first authenticated request code = %d, want 0", response.Code)
	}
}

// newRateLimitMetricsRouter wires a recorder (for /metrics) plus the given
// limiter options; authEnabled false leaves the single-user demo behavior.
func newRateLimitMetricsRouter(t *testing.T, authEnabled bool, opts httpx.RateLimitOptions) http.Handler {
	t.Helper()
	handler, _ := newAuthRouter(t, func(deps *httpx.Deps, st *store.Store) {
		recorder, err := telemetry.New(context.Background(), telemetry.Config{
			ServiceName: "test-agent",
		}, st, testLogger())
		if err != nil {
			t.Fatalf("build telemetry: %v", err)
		}
		t.Cleanup(func() { _ = recorder.Close(context.Background()) })
		deps.Recorder = recorder
		deps.RateLimit = opts
		if !authEnabled {
			deps.Auth = nil
		}
	})
	return handler
}

func TestRateLimitIPRejectionIncrementsMetric(t *testing.T) {
	handler := newRateLimitMetricsRouter(t, false, httpx.RateLimitOptions{Enabled: true, RPS: 1, Burst: 1})

	// Burst 1: the first request is served, the second is throttled. Throttled
	// responses still carry HTTP 200, so assert on the envelope code.
	if envelope := decodeMiddlewareEnvelope(t, middlewareRequest(t, handler, http.MethodGet, "/api/version", nil)); envelope.Code != 0 {
		t.Fatalf("first request code = %d, want 0", envelope.Code)
	}
	if envelope := decodeMiddlewareEnvelope(t, middlewareRequest(t, handler, http.MethodGet, "/api/version", nil)); envelope.Code != dto.CodeTooManyRequests {
		t.Fatalf("second request code = %d, want %d", envelope.Code, dto.CodeTooManyRequests)
	}

	// /metrics is not exempt from the IP bucket, so scrape from another client
	// address than the one that just exhausted its tokens.
	body := scrapeMetricsFrom(t, handler, "192.0.2.99:1234")
	requireMetricValue(t, body, `rate_limit_rejected_total{scope="ip"}`, "1")
	if strings.Contains(body, `rate_limit_rejected_total{scope="user"}`) {
		t.Fatalf("user scope counted without a user bucket\n%s", body)
	}
	// Throttled responses keep HTTP 200, so the request metric is unchanged.
	requireMetricValue(t, body, `http_requests_total{method="GET",route="/api/version",status="200"}`, "2")
}

func scrapeMetricsFrom(t *testing.T, handler http.Handler, remoteAddr string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestRateLimitUserRejectionIncrementsMetric(t *testing.T) {
	handler := newRateLimitMetricsRouter(t, true, userBucketOptions(1))
	tokenA := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))

	getAuthAPI(t, handler, "/api/sessions", tokenA)
	if _, response := getAuthAPI(t, handler, "/api/sessions", tokenA); response.Code != dto.CodeTooManyRequests {
		t.Fatalf("second request code = %d, want %d", response.Code, dto.CodeTooManyRequests)
	}

	body := scrapeMetrics(t, handler)
	requireMetricValue(t, body, `rate_limit_rejected_total{scope="user"}`, "1")
	if strings.Contains(body, `rate_limit_rejected_total{scope="ip"}`) {
		t.Fatalf("ip scope counted while only the user bucket rejected\n%s", body)
	}
}
