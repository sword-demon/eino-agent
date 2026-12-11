package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// eventRoute is the only gateway path. The handler behind it authenticates
// every delivery itself (each channel verifies its own HMAC signature), which
// is why the route is mounted outside bearer-token authentication.
const eventRoute = "/api/events/:channel"

// mountEvents registers the inbound webhook gateway. deps.Events is nil when
// the router feature is disabled, in which case no route exists (404) and the
// service behaves exactly as without the feature.
//
// The route deliberately sits in front of authentication: an external provider
// (GitHub, a mail relay, an IM platform) cannot present a bearer token, so each
// channel proves itself with a shared-secret signature instead. Bearer
// authentication still protects every other endpoint.
func mountEvents(router *gin.Engine, events http.Handler) {
	if events == nil {
		return
	}
	router.POST(eventRoute, gin.WrapH(events))
}
