package httpx

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"eino-agent/internal/auth"
	"eino-agent/internal/conversation"
	"eino-agent/internal/dto"
	"eino-agent/internal/telemetry"
)

const authUserKey = "auth_user_id"

// RevocationChecker answers whether a token was revoked, either directly (its
// hash is blacklisted) or through its user's cutoff. *store.Store implements
// it; the interface lives here so the router does not depend on the store.
type RevocationChecker interface {
	Revoked(ctx context.Context, tokenHash, userID string, issuedAt time.Time) (bool, error)
}

// authPublicPaths stay reachable without a token: health/build probes and the
// Prometheus scrape endpoint never carry one.
var authPublicPaths = map[string]bool{
	"/healthz":     true,
	"/api/version": true,
	"/metrics":     true,
}

// authPublicPrefixes are path subtrees exempt from bearer authentication. The
// inbound webhook gateway lives here because an external provider cannot hold a
// token; each channel authenticates its delivery with its own HMAC signature.
// The endpoint is still rate-limited by the IP bucket in front of this
// middleware.
var authPublicPrefixes = []string{"/api/events/"}

// isAuthPublic reports whether path skips bearer authentication.
func isAuthPublic(path string) bool {
	if authPublicPaths[path] {
		return true
	}
	for _, prefix := range authPublicPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// authMiddleware rejects requests without a valid, unrevoked bearer token. It
// is only installed when a verifier is configured (router.go). It answers only
// "who are you" (401); resource ownership stays in the handlers (403 or not
// found).
//
// The three steps are deliberately ordered: verify the signature, ask the
// revocation tables, then record the identity. A revocation lookup failure is
// a 500, never a pass: failing open would silently re-enable revoked tokens.
func authMiddleware(verifier *auth.Verifier, revocations RevocationChecker, recorder *telemetry.Recorder, logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodOptions || isAuthPublic(c.Request.URL.Path) {
			c.Next()
			return
		}
		ctx := c.Request.Context()
		token, ok := bearerToken(c.GetHeader("Authorization"))
		if !ok {
			recorder.RecordAuthRejected(ctx, telemetry.AuthRejectReasonMissing)
			abortUnauthorized(c)
			return
		}
		claims, err := verifier.Verify(token)
		if err != nil {
			recorder.RecordAuthRejected(ctx, telemetry.AuthRejectReasonInvalid)
			abortUnauthorized(c)
			return
		}
		if revocations != nil {
			revoked, err := revocations.Revoked(ctx, auth.HashToken(token), claims.UserID, claims.IssuedAt)
			if err != nil {
				// Not a 401: a broken revocation table must not look like a bad
				// token, and it must not let the request through either. The token
				// itself never reaches the log, only the request id.
				logger.Warn("token revocation lookup failed", "error", err, "request_id", traceID(c))
				c.AbortWithStatusJSON(http.StatusOK, dto.Error(dto.CodeInternal, "internal server error", traceID(c)))
				return
			}
			if revoked {
				recorder.RecordAuthRejected(ctx, telemetry.AuthRejectReasonRevoked)
				abortUnauthorized(c)
				return
			}
		}
		c.Set(authUserKey, claims.UserID)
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
