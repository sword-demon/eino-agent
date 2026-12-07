package httpx

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// CORSOptions configures cross-origin access. AllowedOrigins is empty by
// default: the browser API stays same-origin until an operator opts in.
type CORSOptions struct {
	AllowedOrigins   []string
	AllowCredentials bool
	MaxAge           time.Duration
}

const (
	corsAllowMethods  = "GET, POST, DELETE, OPTIONS"
	corsAllowHeaders  = "Accept, Authorization, Content-Type, Last-Event-ID, X-Request-ID"
	corsExposeHeaders = "X-Request-ID"
)

func corsMiddleware(opts CORSOptions) gin.HandlerFunc {
	allowAll := false
	origins := make(map[string]struct{}, len(opts.AllowedOrigins))
	for _, origin := range opts.AllowedOrigins {
		normalized := normalizeOrigin(origin)
		switch normalized {
		case "":
			continue
		case "*":
			allowAll = true
		default:
			origins[normalized] = struct{}{}
		}
	}

	maxAge := int(opts.MaxAge.Seconds())
	if maxAge < 0 {
		maxAge = 0
	}

	return func(c *gin.Context) {
		// Responses vary by Origin whether or not the header is present.
		c.Header("Vary", "Origin")

		origin := normalizeOrigin(c.GetHeader("Origin"))
		if origin == "" {
			c.Next()
			return
		}

		allowed := allowAll || originAllowed(origins, origin)
		if !allowed {
			// Execute normal same-origin handling for non-preflight requests;
			// the browser blocks the response because no CORS headers follow.
			if !isPreflight(c.Request) {
				c.Next()
				return
			}
			c.AbortWithStatus(http.StatusNoContent)
			return
		}

		if allowAll && !opts.AllowCredentials {
			c.Header("Access-Control-Allow-Origin", "*")
		} else {
			c.Header("Access-Control-Allow-Origin", origin)
		}
		if opts.AllowCredentials {
			c.Header("Access-Control-Allow-Credentials", "true")
		}
		c.Header("Access-Control-Expose-Headers", corsExposeHeaders)

		if isPreflight(c.Request) {
			c.Header("Access-Control-Allow-Methods", corsAllowMethods)
			c.Header("Access-Control-Allow-Headers", corsAllowHeaders)
			c.Header("Access-Control-Max-Age", strconv.Itoa(maxAge))
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
}

func originAllowed(origins map[string]struct{}, origin string) bool {
	_, ok := origins[origin]
	return ok
}

// normalizeOrigin lowercases and strips a trailing slash so configured and
// request values compare consistently.
func normalizeOrigin(origin string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(origin)), "/")
}
