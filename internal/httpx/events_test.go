package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/auth"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
)

// stubEvents accepts every webhook and records that it was reached.
func stubEvents(reached *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*reached = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"task_ids":[],"duplicate":false}}`))
	})
}

func newEventsRouter(t *testing.T, events http.Handler, verifier *auth.Verifier) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler, _ := httpx.NewRouter(httpx.Deps{
		Logger: testLogger(),
		Build: dto.BuildInfo{
			Version: "test-version",
			Commit:  "test-commit",
			BuiltAt: "2026-12-07T00:00:00Z",
		},
		MaxBodyBytes: 1 << 20,
		Auth:         verifier,
		Events:       events,
	})
	return handler
}

func TestEventsRouteMountedWhenHandlerProvided(t *testing.T) {
	reached := false
	handler := newEventsRouter(t, stubEvents(&reached), nil)

	request := httptest.NewRequest(http.MethodPost, "/api/events/im", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if !reached {
		t.Fatal("the events handler was not reached")
	}
}

func TestEventsRouteAbsentWithoutHandler(t *testing.T) {
	handler := newEventsRouter(t, nil, nil)

	request := httptest.NewRequest(http.MethodPost, "/api/events/im", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 while the router feature is off", recorder.Code)
	}
}

func TestEventsRouteSkipsBearerAuth(t *testing.T) {
	verifier, err := auth.NewVerifier(strings.Repeat("s", auth.MinSecretBytes))
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	reached := false
	handler := newEventsRouter(t, stubEvents(&reached), verifier)

	// No Authorization header: an external provider cannot present one, so the
	// route must still reach the channel handler that verifies its signature.
	request := httptest.NewRequest(http.MethodPost, "/api/events/im", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || !reached {
		t.Fatalf("status = %d (reached=%v), want 200", recorder.Code, reached)
	}

	// Another endpoint stays protected: the exemption is route-scoped.
	request = httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sessions status = %d, want 200 (envelope)", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "401") {
		t.Fatalf("protected endpoint was not rejected: %s", recorder.Body.String())
	}
}
