package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"eino-agent/internal/auth"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
	"eino-agent/internal/telemetry"
)

// signAuthTokenAt mints a token with an explicit iat. A zero issuedAt leaves
// the claim out, which is how tokens without iat are exercised.
func signAuthTokenAt(t *testing.T, secret, sub string, issuedAt, expires time.Time) string {
	t.Helper()
	claims := jwt.MapClaims{
		"sub": sub,
		"exp": expires.Unix(),
	}
	if !issuedAt.IsZero() {
		claims["iat"] = issuedAt.Unix()
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

// newRevocationRouter wires authentication with the real store as the
// revocation lookup, optionally swapping in a failing checker.
func newRevocationRouter(t *testing.T, revocations httpx.RevocationChecker) (http.Handler, *store.Store) {
	t.Helper()
	return newAuthRouter(t, func(deps *httpx.Deps, _ *store.Store) {
		deps.Revocations = revocations
	})
}

func TestRevokedTokenIsRejected(t *testing.T) {
	handler, st := newAuthRouter(t, func(deps *httpx.Deps, st *store.Store) {
		deps.Revocations = st
	})
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	tokenA := signAuthTokenAt(t, authTestSecret, "user-a", time.Now().Add(-time.Minute), expires)
	tokenB := signAuthTokenAt(t, authTestSecret, "user-b", time.Now().Add(-time.Minute), expires)

	if _, response := getAuthAPI(t, handler, "/api/sessions", tokenA); response.Code != 0 {
		t.Fatalf("token before revocation code = %d, want 0", response.Code)
	}

	if err := st.RevokeToken(ctx, auth.HashToken(tokenA), "user-a", expires, time.Now().UTC()); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	rec, response := getAuthAPI(t, handler, "/api/sessions", tokenA)
	if response.Code != dto.CodeUnauthorized {
		t.Fatalf("revoked token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
	// The 401 must look exactly like a bad token: same body, same header.
	if response.Message != "authentication required" {
		t.Fatalf("message = %q, want authentication required", response.Message)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
	}

	if _, response := getAuthAPI(t, handler, "/api/sessions", tokenB); response.Code != 0 {
		t.Fatalf("another user's token code = %d, want 0", response.Code)
	}
}

func TestUserRevocationCutoffRejectsOnlyOlderTokens(t *testing.T) {
	handler, st := newAuthRouter(t, func(deps *httpx.Deps, st *store.Store) {
		deps.Revocations = st
	})
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	expires := now.Add(time.Hour)

	old := signAuthTokenAt(t, authTestSecret, "user-c", now.Add(-time.Hour), expires)
	fresh := signAuthTokenAt(t, authTestSecret, "user-c", now.Add(time.Minute), expires)
	noIssuedAt := signAuthToken(t, authTestSecret, "user-c", expires)

	if _, response := getAuthAPI(t, handler, "/api/sessions", old); response.Code != 0 {
		t.Fatalf("token before revocation code = %d, want 0", response.Code)
	}

	if err := st.RevokeUserBefore(ctx, "user-c", now, now); err != nil {
		t.Fatalf("RevokeUserBefore: %v", err)
	}

	if _, response := getAuthAPI(t, handler, "/api/sessions", old); response.Code != dto.CodeUnauthorized {
		t.Fatalf("old token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
	if _, response := getAuthAPI(t, handler, "/api/sessions", fresh); response.Code != 0 {
		t.Fatalf("token issued after the cutoff code = %d, want 0", response.Code)
	}
	// Without iat the token cannot prove it postdates the cutoff.
	if _, response := getAuthAPI(t, handler, "/api/sessions", noIssuedAt); response.Code != dto.CodeUnauthorized {
		t.Fatalf("token without iat code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
}

// switchableRevocations lets a test fail the lookup and then recover.
type switchableRevocations struct {
	err error
}

func (s *switchableRevocations) Revoked(context.Context, string, string, time.Time) (bool, error) {
	return false, s.err
}

func TestRevocationLookupFailureIsInternalError(t *testing.T) {
	fake := &switchableRevocations{err: errors.New("revocation table unavailable")}
	handler, st := newRevocationRouter(t, fake)
	token := signAuthTokenAt(t, authTestSecret, "user-a", time.Now().Add(-time.Minute), time.Now().Add(time.Hour))

	rec := postChat(t, handler, `{"content":"hello"}`, map[string]string{"Authorization": "Bearer " + token})
	if rec.Code != http.StatusOK {
		t.Fatalf("http status = %d, want 200", rec.Code)
	}
	envelope := decodeMiddlewareEnvelope(t, rec)
	if envelope.Code != dto.CodeInternal {
		t.Fatalf("code = %d, want %d", envelope.Code, dto.CodeInternal)
	}
	if envelope.Message != "internal server error" {
		t.Fatalf("message = %q, want internal server error", envelope.Message)
	}
	if envelope.TraceID == "" {
		t.Fatal("500 response is missing trace_id")
	}
	// The handler must not run: a failed lookup rejects the request instead of
	// letting it through as an anonymous or partially identified caller.
	sessions, err := st.ListSessions(context.Background(), "user-a")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("failed lookup still created %d session(s)", len(sessions))
	}

	fake.err = nil
	if _, response := getAuthAPI(t, handler, "/api/sessions", token); response.Code != 0 {
		t.Fatalf("token after recovery code = %d, want 0", response.Code)
	}
}

// alwaysRevoked reports every token revoked and fails the lookup; public paths
// must never consult it.
type alwaysRevoked struct{}

func (alwaysRevoked) Revoked(context.Context, string, string, time.Time) (bool, error) {
	return true, errors.New("should not be called")
}

func TestRevocationSkippedForPublicPaths(t *testing.T) {
	// A recorder is required for /metrics to be registered at all; without one
	// Gin answers 404 and the assertion below would be vacuous.
	handler, _ := newAuthRouter(t, func(deps *httpx.Deps, st *store.Store) {
		recorder, err := telemetry.New(context.Background(), telemetry.Config{
			ServiceName: "test-agent",
		}, st, testLogger())
		if err != nil {
			t.Fatalf("build telemetry: %v", err)
		}
		t.Cleanup(func() { _ = recorder.Close(context.Background()) })
		deps.Recorder = recorder
		deps.Revocations = alwaysRevoked{}
	})

	for _, path := range []string{"/healthz", "/api/version"} {
		if rec := middlewareRequest(t, handler, http.MethodGet, path, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", path, rec.Code)
		}
	}

	// /metrics serves the Prometheus text, so a 401/500 envelope would have
	// replaced it: reaching the exposition proves the checker was not consulted.
	rec := middlewareRequest(t, handler, http.MethodGet, "/metrics", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "# HELP") {
		t.Fatalf("/metrics body is not the exposition format: %q", body)
	}
}

func TestAuthRejectionMetrics(t *testing.T) {
	handler, st := newAuthRouter(t, func(deps *httpx.Deps, st *store.Store) {
		recorder, err := telemetry.New(context.Background(), telemetry.Config{
			ServiceName: "test-agent",
		}, st, testLogger())
		if err != nil {
			t.Fatalf("build telemetry: %v", err)
		}
		t.Cleanup(func() { _ = recorder.Close(context.Background()) })
		deps.Recorder = recorder
		deps.Revocations = st
	})
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	token := signAuthTokenAt(t, authTestSecret, "user-a", time.Now().Add(-time.Minute), expires)

	// missing: no Authorization header at all.
	if _, response := getAuthAPI(t, handler, "/api/sessions", ""); response.Code != dto.CodeUnauthorized {
		t.Fatalf("missing token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
	// invalid: a well-formed header with a token that does not verify.
	if _, response := getAuthAPI(t, handler, "/api/sessions", "not-a-jwt"); response.Code != dto.CodeUnauthorized {
		t.Fatalf("invalid token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
	// revoked: the token verifies but its hash is blacklisted.
	if err := st.RevokeToken(ctx, auth.HashToken(token), "user-a", expires, time.Now().UTC()); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, response := getAuthAPI(t, handler, "/api/sessions", token); response.Code != dto.CodeUnauthorized {
		t.Fatalf("revoked token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}

	body := scrapeMetrics(t, handler)
	requireMetricValue(t, body, `auth_rejected_total{reason="missing"}`, "1")
	requireMetricValue(t, body, `auth_rejected_total{reason="invalid"}`, "1")
	requireMetricValue(t, body, `auth_rejected_total{reason="revoked"}`, "1")
}
