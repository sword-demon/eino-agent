package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxEventBodyBytes caps one webhook body. Events carry text, not files, so a
// megabyte is generous and keeps a hostile payload from being buffered whole.
const maxEventBodyBytes int64 = 1 << 20

// eventPathPrefix is where the gateway expects to be mounted, both by the
// standalone Handler and by the Gin route in internal/httpx.
const eventPathPrefix = "/api/events/"

// sseHeartbeatInterval keeps an idle state stream alive through proxies that cut
// silent connections. It carries no information; it only proves liveness.
const sseHeartbeatInterval = 15 * time.Second

// envelope is the response shape every endpoint of this service uses: HTTP
// status carries transport meaning, Code carries the application result.
type envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// eventData is the success payload of the event gateway. Filtered events are a
// success (the sender delivered correctly) that produced no work by design, so
// the reason travels in the body rather than the status line.
type eventData struct {
	TaskIDs       []string `json:"task_ids"`
	Duplicate     bool     `json:"duplicate"`
	Filtered      bool     `json:"filtered,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	CacheHit      bool     `json:"cache_hit,omitempty"`
	Clarification string   `json:"clarification,omitempty"`
	DedupeLayer   string   `json:"dedupe_layer,omitempty"`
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

	if r.intake != nil {
		r.serveAccepted(w, event)
		return
	}

	// Legacy synchronous path: no intake configured, so the decision runs in the
	// request. Kept for tests and for embeddings of the router without a queue.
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
			TaskIDs:       taskIDs,
			Duplicate:     handled.Duplicate,
			Filtered:      handled.Filtered,
			Reason:        handled.FilterReason,
			CacheHit:      handled.CacheHit,
			Clarification: handled.Clarification,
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

// acceptedData is the 202 payload. status_url is relative to the service root so a
// provider can poll it without knowing the deployment's hostname.
type acceptedData struct {
	JobID     string `json:"job_id"`
	State     string `json:"state"`
	StatusURL string `json:"status_url"`
	StreamURL string `json:"stream_url"`
}

// serveAccepted hands the event to the intake and answers 202 immediately.
func (r *Router) serveAccepted(w http.ResponseWriter, event ChannelEvent) {
	job, err := r.intake.Submit(event)
	if err != nil {
		// Capacity, not content: 503 with Retry-After is what makes a sender
		// redeliver instead of dropping the event.
		w.Header().Set("Retry-After", "5")
		writeEnvelope(w, http.StatusServiceUnavailable, envelope{
			Code: http.StatusServiceUnavailable, Message: err.Error(),
		})
		return
	}
	w.Header().Set("Location", jobStatusPath(job.ID))
	writeEnvelope(w, http.StatusAccepted, envelope{
		Code:    0,
		Message: "accepted",
		Data: acceptedData{
			JobID:     job.ID,
			State:     string(job.State),
			StatusURL: jobStatusPath(job.ID),
			StreamURL: jobStatusPath(job.ID) + "/stream",
		},
	})
}

// jobStatusPath is the pollable address of one job.
func jobStatusPath(jobID string) string {
	return eventPathPrefix + "jobs/" + jobID
}

// serveJob serves GET /api/events/jobs/{id}: the poll surface for a provider that
// wants the outcome without holding the connection open.
func (r *Router) serveJob(w http.ResponseWriter, req *http.Request) {
	jobID := jobIDFromPath(req.URL.Path)
	if jobID == "" {
		writeEnvelope(w, http.StatusNotFound, envelope{Code: http.StatusNotFound, Message: "unknown job"})
		return
	}
	job, ok := r.intake.Job(jobID)
	if !ok {
		writeEnvelope(w, http.StatusNotFound, envelope{Code: http.StatusNotFound, Message: "unknown job"})
		return
	}
	if !job.State.Terminal() {
		// Tell the poller when to come back. One second matches a decision's
		// scale; a provider with a slower cadence simply ignores it.
		w.Header().Set("Retry-After", "1")
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 0, Message: "ok", Data: toJobView(job)})
}

// serveJobStream serves GET /api/events/jobs/{id}/stream: the same states pushed
// as they change, so an interactive channel can show progress without a poll loop.
// A dropped connection loses nothing: the job id still answers over the poll
// endpoint.
func (r *Router) serveJobStream(w http.ResponseWriter, req *http.Request) {
	jobID := jobIDFromPath(strings.TrimSuffix(req.URL.Path, "/stream"))
	if jobID == "" {
		writeEnvelope(w, http.StatusNotFound, envelope{Code: http.StatusNotFound, Message: "unknown job"})
		return
	}
	job, ok := r.intake.Job(jobID)
	if !ok {
		writeEnvelope(w, http.StatusNotFound, envelope{Code: http.StatusNotFound, Message: "unknown job"})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeEnvelope(w, http.StatusInternalServerError, envelope{
			Code: http.StatusInternalServerError, Message: "streaming is not supported",
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(job Job) bool {
		payload, err := json.Marshal(toJobView(job))
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: state\ndata: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// Always send the current state first: a client that subscribes after the job
	// finished still learns the outcome.
	if !writeEvent(job) || job.State.Terminal() {
		return
	}

	updates, cancel, ok := r.intake.Subscribe(jobID)
	if !ok {
		// The job finished between the read and the subscribe.
		if latest, found := r.intake.Job(jobID); found {
			writeEvent(latest)
		}
		return
	}
	defer cancel()

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case update, open := <-updates:
			if !open {
				return
			}
			if !writeEvent(update) || update.State.Terminal() {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// jobView is the wire shape of a job.
type jobView struct {
	JobID         string   `json:"job_id"`
	State         string   `json:"state"`
	EventID       string   `json:"event_id,omitempty"`
	Channel       string   `json:"channel,omitempty"`
	TaskIDs       []string `json:"task_ids,omitempty"`
	Duplicate     bool     `json:"duplicate,omitempty"`
	Filtered      bool     `json:"filtered,omitempty"`
	FilterReason  string   `json:"reason,omitempty"`
	CacheHit      bool     `json:"cache_hit,omitempty"`
	Clarification string   `json:"clarification,omitempty"`
	DedupeLayer   string   `json:"dedupe_layer,omitempty"`
	Error         string   `json:"error,omitempty"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
}

func toJobView(job Job) jobView {
	taskIDs := job.TaskIDs
	if taskIDs == nil {
		taskIDs = []string{}
	}
	return jobView{
		JobID:         job.ID,
		State:         string(job.State),
		EventID:       job.EventID,
		Channel:       job.Channel,
		TaskIDs:       taskIDs,
		Duplicate:     job.Duplicate,
		Filtered:      job.Filtered,
		FilterReason:  job.FilterReason,
		CacheHit:      job.CacheHit,
		Clarification: job.Clarification,
		DedupeLayer:   job.DedupeLayer,
		Error:         job.Error,
		CreatedAt:     job.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     job.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// jobIDFromPath extracts the id from /api/events/jobs/{id}.
func jobIDFromPath(path string) string {
	trimmed := strings.Trim(strings.TrimPrefix(path, eventPathPrefix), "/")
	if !strings.HasPrefix(trimmed, "jobs/") {
		return ""
	}
	id := strings.TrimPrefix(trimmed, "jobs/")
	if id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}
