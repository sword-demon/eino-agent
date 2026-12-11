package router

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// maxEventBodyBytes caps one webhook body. Events carry text, not files, so a
// megabyte is generous and keeps a hostile payload from being buffered whole.
const maxEventBodyBytes int64 = 1 << 20

// eventPathPrefix is where the gateway expects to be mounted, both by the
// standalone Handler and by the Gin route in internal/httpx.
const eventPathPrefix = "/api/events/"

// envelope is the response shape every endpoint of this service uses: HTTP
// status carries transport meaning, Code carries the application result.
type envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// eventData is the success payload of the event gateway.
type eventData struct {
	TaskIDs   []string `json:"task_ids"`
	Duplicate bool     `json:"duplicate"`
}

// serveEvent handles POST /api/events/{channel}.
func (r *Router) serveEvent(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeEnvelope(w, http.StatusMethodNotAllowed, envelope{
			Code: http.StatusMethodNotAllowed, Message: "method not allowed",
		})
		return
	}

	name := channelFromPath(req.URL.Path)
	if name == "" {
		writeEnvelope(w, http.StatusNotFound, envelope{
			Code: http.StatusNotFound, Message: "unknown channel",
		})
		return
	}
	channel, ok := r.channels[name]
	if !ok {
		writeEnvelope(w, http.StatusNotFound, envelope{
			Code: http.StatusNotFound, Message: "unknown channel",
		})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxEventBodyBytes))
	if err != nil {
		writeEnvelope(w, http.StatusBadRequest, envelope{
			Code: http.StatusBadRequest, Message: "read body failed",
		})
		return
	}

	event, err := channel.Parse(req.Header, body)
	if err != nil {
		// Signature failures are 401 (who are you), payload failures are 400
		// (what did you send). Neither reveals which check failed beyond that.
		status := http.StatusBadRequest
		if errors.Is(err, ErrUnauthorized) {
			status = http.StatusUnauthorized
		}
		r.logger.Warn("event rejected", "channel", name, "status", status, "error", err)
		writeEnvelope(w, status, envelope{Code: status, Message: err.Error()})
		return
	}

	handled, err := r.Handle(req.Context(), event)
	if err != nil {
		// Retry only what a retry can fix. Queue full and a closed pool are
		// transient (503), but a decision that produced nothing dispatchable is
		// deterministic: answering 503 would make the sender retry forever, and
		// with a model-backed router every retry would pay for another decision.
		status := http.StatusServiceUnavailable
		if errors.Is(err, ErrInvalidTask) {
			status = http.StatusInternalServerError
		}
		r.logger.Warn("event not dispatched",
			"channel", name, "event_id", event.ID, "status", status, "error", err)
		writeEnvelope(w, status, envelope{Code: status, Message: err.Error()})
		return
	}

	taskIDs := handled.TaskIDs
	if taskIDs == nil {
		taskIDs = []string{}
	}
	writeEnvelope(w, http.StatusOK, envelope{
		Code:    0,
		Message: "ok",
		Data: eventData{
			TaskIDs:   taskIDs,
			Duplicate: handled.Duplicate,
		},
	})
}

// channelFromPath extracts the channel name from /api/events/{name}. Anything
// with extra segments is not a channel route.
func channelFromPath(path string) string {
	if !strings.HasPrefix(path, eventPathPrefix) {
		return ""
	}
	name := strings.Trim(strings.TrimPrefix(path, eventPathPrefix), "/")
	if name == "" || strings.Contains(name, "/") {
		return ""
	}
	return name
}

// writeEnvelope encodes one response with the given transport status.
func writeEnvelope(w http.ResponseWriter, status int, payload envelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
