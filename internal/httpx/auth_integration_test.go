package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"eino-agent/internal/agent"
	"eino-agent/internal/auth"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/store"
)

const authTestSecret = "0123456789abcdef0123456789abcdef" // 32 bytes

func signAuthToken(t *testing.T, secret, sub string, expires time.Time) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": sub,
		"exp": expires.Unix(),
	})
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

func newAuthTestRouter(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	return newAuthRouter(t, nil)
}

// newAuthRouter wires the full stack with authentication enabled and lets the
// caller adjust the deps, which is how rate-limit tests add buckets or a
// recorder without duplicating the store/agent setup.
func newAuthRouter(t *testing.T, configure func(*httpx.Deps, *store.Store)) (http.Handler, *store.Store) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"), 5*time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	assistant, err := agent.New(context.Background(), &historyModel{}, "You are a test assistant.", 4)
	if err != nil {
		t.Fatalf("build agent: %v", err)
	}
	service, err := conversation.New(st, assistant, testLogger())
	if err != nil {
		t.Fatalf("build conversation service: %v", err)
	}
	verifier, err := auth.NewVerifier(authTestSecret)
	if err != nil {
		t.Fatalf("build verifier: %v", err)
	}
	deps := httpx.Deps{
		Chat:     service,
		Sessions: service,
		Logger:   testLogger(),
		Auth:     verifier,
		Build:    dto.BuildInfo{Version: "test-version"},
	}
	if configure != nil {
		configure(&deps, st)
	}
	h, _ := httpx.NewRouter(deps)
	return h, st
}

func getAuthAPI(t *testing.T, handler http.Handler, path, token string) (*httptest.ResponseRecorder, apiResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s http status = %d, want 200: %s", path, rec.Code, rec.Body.String())
	}
	var response apiResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode GET %s response %q: %v", path, rec.Body.String(), err)
	}
	return rec, response
}

func TestAuthRequiresBearerToken(t *testing.T) {
	handler, _ := newAuthTestRouter(t)

	rec, response := getAuthAPI(t, handler, "/api/sessions", "")
	if response.Code != dto.CodeUnauthorized {
		t.Fatalf("no token code = %d, want %d", response.Code, dto.CodeUnauthorized)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
	}

	badTokens := map[string]string{
		"malformed":    "not-a-jwt",
		"wrong secret": signAuthToken(t, "ffffffffffffffffffffffffffffffff", "user-a", time.Now().Add(time.Hour)),
		"expired":      signAuthToken(t, authTestSecret, "user-a", time.Now().Add(-time.Minute)),
	}
	for name, token := range badTokens {
		if _, response := getAuthAPI(t, handler, "/api/sessions", token); response.Code != dto.CodeUnauthorized {
			t.Fatalf("%s token code = %d, want %d", name, response.Code, dto.CodeUnauthorized)
		}
	}

	if _, response := getAuthAPI(t, handler, "/healthz", ""); response.Code != 0 {
		// /healthz answers a bare JSON body, not the envelope; reaching this
		// point at all means the middleware let it through.
		t.Fatalf("healthz was blocked: %+v", response)
	}
	if _, response := getAuthAPI(t, handler, "/api/version", ""); response.Code != 0 {
		t.Fatalf("version code = %d, want 0", response.Code)
	}
}

func TestAuthScopesRequestsToTokenSubject(t *testing.T) {
	handler, st := newAuthTestRouter(t)
	ctx := context.Background()
	tokenA := signAuthToken(t, authTestSecret, "user-a", time.Now().Add(time.Hour))
	tokenB := signAuthToken(t, authTestSecret, "user-b", time.Now().Add(time.Hour))

	rec := postChat(t, handler, `{"content":"hello"}`, map[string]string{"Authorization": "Bearer " + tokenA})
	var chat chatEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &chat); err != nil {
		t.Fatalf("decode chat response %q: %v", rec.Body.String(), err)
	}
	if chat.Code != 0 || chat.Data.SessionID == "" {
		t.Fatalf("chat code = %d, message = %q, session = %q", chat.Code, chat.Message, chat.Data.SessionID)
	}
	session, err := st.GetSession(ctx, chat.Data.SessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if session.UserID != "user-a" {
		t.Fatalf("session user = %q, want user-a", session.UserID)
	}

	_, listA := getAuthAPI(t, handler, "/api/sessions", tokenA)
	var pageA sessionPage
	if err := json.Unmarshal(listA.Data, &pageA); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(pageA.Items) != 1 || pageA.Items[0].ID != chat.Data.SessionID {
		t.Fatalf("user-a sessions = %+v", pageA.Items)
	}

	_, listB := getAuthAPI(t, handler, "/api/sessions", tokenB)
	var pageB sessionPage
	if err := json.Unmarshal(listB.Data, &pageB); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(pageB.Items) != 0 {
		t.Fatalf("user-b sees %d sessions, want 0", len(pageB.Items))
	}

	_, other := getAuthAPI(t, handler, "/api/sessions/"+chat.Data.SessionID, tokenB)
	if other.Code != dto.CodeForbidden {
		t.Fatalf("cross-user get code = %d, want %d", other.Code, dto.CodeForbidden)
	}
}

func TestAuthDisabledFallsBackToDemoUser(t *testing.T) {
	handler, st := newTestRouter(t, &historyModel{})

	rec := postChat(t, handler, `{"content":"hello"}`, nil)
	var chat chatEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &chat); err != nil {
		t.Fatalf("decode chat response %q: %v", rec.Body.String(), err)
	}
	if chat.Code != 0 || chat.Data.SessionID == "" {
		t.Fatalf("chat code = %d, message = %q, session = %q", chat.Code, chat.Message, chat.Data.SessionID)
	}
	session, err := st.GetSession(context.Background(), chat.Data.SessionID)
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
	if session.UserID != conversation.DemoUserID {
		t.Fatalf("session user = %q, want %q", session.UserID, conversation.DemoUserID)
	}
}
