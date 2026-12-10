package httpx

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/auth"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
)

const authUserKey = "auth_user_id"

// authPublicPaths stay reachable without a token: health/build probes and the
// Prometheus scrape endpoint never carry one.
var authPublicPaths = map[string]bool{
	"/healthz":     true,
	"/api/version": true,
	"/metrics":     true,
}

// authMiddleware rejects requests without a valid bearer token. It is only
// installed when a verifier is configured (router.go). It answers only "who
// are you" (401); resource ownership stays in the handlers (403 or not found).
func authMiddleware(verifier *auth.Verifier) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions || authPublicPaths[c.Request.URL.Path] {
			c.Next()
			return
		}
		token, ok := bearerToken(c.GetHeader("Authorization"))
		if !ok {
			abortUnauthorized(c)
			return
		}
		userID, err := verifier.UserID(token)
		if err != nil {
			abortUnauthorized(c)
			return
		}
		c.Set(authUserKey, userID)
		c.Next()
	}
}

// bearerToken parses "Bearer <token>" case-insensitively. Anything else,
// including extra fields, is not a bearer credential.
func bearerToken(header string) (string, bool) {
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return "", false
	}
	return fields[1], true
}

// abortUnauthorized uses the project envelope convention: HTTP 200 with a 401
// code, one message for every failure so probes learn nothing from the body.
func abortUnauthorized(c *gin.Context) {
	c.Header("WWW-Authenticate", "Bearer")
	c.AbortWithStatusJSON(http.StatusOK, dto.Error(dto.CodeUnauthorized, "authentication required", traceID(c)))
}

// requestUserID returns the authenticated identity, falling back to the demo
// user when auth is disabled so the single-user behavior is unchanged.
func requestUserID(c *gin.Context) string {
	if value, ok := c.Get(authUserKey); ok {
		if userID, _ := value.(string); userID != "" {
			return userID
		}
	}
	return conversation.DemoUserID
}
