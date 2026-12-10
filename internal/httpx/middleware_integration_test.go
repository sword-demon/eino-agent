package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/httpx"
)

type middlewareEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

func middlewareRequest(t *testing.T, handler http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeMiddlewareEnvelope(t *testing.T, rec *httptest.ResponseRecorder) middlewareEnvelope {
	t.Helper()
	var envelope middlewareEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return envelope
}

func TestRateLimitRejectsBeyondBurst(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger:    testLogger(),
		RateLimit: httpx.RateLimitOptions{Enabled: true, RPS: 1, Burst: 2},
	})

	for i := 0; i < 2; i++ {
		rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", nil)
		if envelope := decodeMiddlewareEnvelope(t, rec); envelope.Code != 0 {
			t.Fatalf("request %d code = %d, want 0", i+1, envelope.Code)
		}
	}

	rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	if retryAfter := rec.Header().Get("Retry-After"); retryAfter == "" {
		t.Fatal("missing Retry-After header on a throttled response")
	}
	envelope := decodeMiddlewareEnvelope(t, rec)
	if envelope.Code != 429 {
		t.Fatalf("code = %d, want 429", envelope.Code)
	}
	if envelope.TraceID == "" {
		t.Fatal("throttled response is missing trace_id")
	}
}

func TestRateLimitExemptsHealthAndPreflight(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger:    testLogger(),
		RateLimit: httpx.RateLimitOptions{Enabled: true, RPS: 1, Burst: 1},
	})

	for i := 0; i < 3; i++ {
		rec := middlewareRequest(t, handler, http.MethodGet, "/healthz", nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
			t.Fatalf("health request %d = %d %q", i+1, rec.Code, rec.Body.String())
		}
	}

	// Preflights never reach the limiter; without CORS configured Gin's 404 is
	// the expected answer, not a throttled 200/code=429 response.
	rec := middlewareRequest(t, handler, http.MethodOptions, "/api/chat", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("preflight status = %d, want 404 (not throttled)", rec.Code)
	}
}

func TestRateLimitDisabledByDefault(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{Logger: testLogger()})

	for i := 0; i < 5; i++ {
		rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", nil)
		if envelope := decodeMiddlewareEnvelope(t, rec); envelope.Code != 0 {
			t.Fatalf("request %d code = %d, want 0", i+1, envelope.Code)
		}
	}
}

func TestCORSSetsHeadersForAllowedOrigin(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		CORS: httpx.CORSOptions{
			AllowedOrigins: []string{"http://localhost:5173"},
			MaxAge:         12 * time.Hour,
		},
	})

	rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", map[string]string{
		"Origin": "http://localhost:5173",
	})
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("allow origin = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "X-Request-ID") {
		t.Fatalf("expose headers = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("allow credentials = %q, want empty", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("vary = %q, want Origin", got)
	}
	if envelope := decodeMiddlewareEnvelope(t, rec); envelope.Code != 0 {
		t.Fatalf("code = %d, want 0", envelope.Code)
	}
}

func TestCORSRejectsDisallowedOrigin(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		CORS:   httpx.CORSOptions{AllowedOrigins: []string{"http://localhost:5173"}},
	})

	rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", map[string]string{
		"Origin": "https://evil.example",
	})
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("allow origin = %q, want empty", got)
	}
	if envelope := decodeMiddlewareEnvelope(t, rec); envelope.Code != 0 {
		t.Fatalf("code = %d, want 0", envelope.Code)
	}
}

func TestCORSPreflight(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		CORS: httpx.CORSOptions{
			AllowedOrigins: []string{"http://localhost:5173"},
			MaxAge:         12 * time.Hour,
		},
	})

	rec := middlewareRequest(t, handler, http.MethodOptions, "/api/chat", map[string]string{
		"Origin":                         "http://localhost:5173",
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "content-type",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("http status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "POST") {
		t.Fatalf("allow methods = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Content-Type") {
		t.Fatalf("allow headers = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Max-Age"); got != "43200" {
		t.Fatalf("max age = %q, want 43200", got)
	}
}

func TestCORSWildcard(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		CORS:   httpx.CORSOptions{AllowedOrigins: []string{"*"}},
	})

	rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", map[string]string{
		"Origin": "https://any.example",
	})
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow origin = %q, want *", got)
	}
}

func TestCORSCredentialsReflectsOrigin(t *testing.T) {
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		CORS: httpx.CORSOptions{
			AllowedOrigins:   []string{"http://localhost:5173"},
			AllowCredentials: true,
		},
	})

	rec := middlewareRequest(t, handler, http.MethodGet, "/api/version", map[string]string{
		"Origin": "http://localhost:5173",
	})
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("allow origin = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("allow credentials = %q, want true", got)
	}
}
