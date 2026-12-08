package telemetry

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/store"
)

func TestMiddlewarePersistsFinalHTTPStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder, saved := newTestRecorder(t, false)

	engine := gin.New()
	engine.Use(recorder.Middleware())
	engine.POST("/api/chat", func(c *gin.Context) {
		ctx, _ := recorder.StartTurn(c.Request.Context(), TurnAttrs{
			SessionID: "session-1",
			TurnID:    "turn-1",
		})
		defer func() {
			if _, err := recorder.FlushTurn(ctx, "", errors.New("model failed")); err != nil {
				t.Errorf("FlushTurn: %v", err)
			}
		}()
		c.Status(http.StatusBadGateway)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{}`))
	req.Header.Set("X-Request-ID", requestID)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, req)

	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadGateway)
	}

	var root, turn *store.Span
	for i := range saved.spans {
		span := &saved.spans[i]
		switch {
		case span.Name == "turn":
			turn = span
		case strings.HasPrefix(span.Name, "HTTP "):
			root = span
		}
	}
	if root == nil || turn == nil {
		t.Fatalf("saved spans = %+v", saved.spans)
	}
	if root.ParentSpanID != nil || root.Status != "error" {
		t.Fatalf("root span = %+v", root)
	}
	if root.TurnID != "turn-1" || root.SessionID != "session-1" {
		t.Fatalf("root identifiers = %+v", root)
	}
	if !strings.Contains(root.Attributes, `"http.response.status_code":502`) {
		t.Fatalf("root attributes = %s", root.Attributes)
	}
	if turn.ParentSpanID == nil || *turn.ParentSpanID != root.ID {
		t.Fatalf("turn parent = %v, want %s", turn.ParentSpanID, root.ID)
	}
}
