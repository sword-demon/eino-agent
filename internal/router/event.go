// Package router receives events from external channels (IM, GitHub, email),
// keeps the shared context every worker decision is made against, decides what
// work an event implies, and hands that work to a Dispatcher.
//
// It deliberately owns no execution tools and runs no tools of its own: it only
// parses, decides and dispatches. The tool allowlist in tools.go is the
// enforceable half of that rule.
//
// Task and Result below intentionally duplicate the shapes defined by
// package worker. Neither package may import the other (the router must stay
// free of execution plumbing, the worker must stay free of channel handling),
// so the composition root in cmd/server converts between them. Keep the two
// definitions field-for-field identical.
package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ChannelEvent is one event as it arrived from a channel, normalised into the
// shape the router and the shared context work with.
type ChannelEvent struct {
	ID      string
	Channel string
	// Kind is what the event is about (chat, CI, issue, ...), independent of
	// the transport that carried it. Empty means "classify me"; normalizeEvent
	// fills it in.
	Kind       EventKind
	SourceID   string
	Actor      string
	Subject    string
	Body       string
	ReceivedAt time.Time
	Metadata   map[string]string
}

// Channel parses one delivery of an external webhook into a ChannelEvent. Parse
// must authenticate the request itself: a channel with no configured secret
// rejects rather than accepts.
type Channel interface {
	Name() string
	Parse(headers http.Header, body []byte) (ChannelEvent, error)
}

// Task is one unit of work the router asks the dispatcher to run. It mirrors
// worker.Task on purpose (see the package comment).
type Task struct {
	ID          string
	Kind        string
	Instruction string
	Channel     string
	EventID     string
	Priority    int
	Metadata    map[string]string
}

// Task status values, mirroring the worker's.
const (
	StatusOK       = "ok"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
)

// Result is the outcome of one task, mirroring worker.Result on purpose.
type Result struct {
	TaskID     string
	Kind       string
	Status     string
	Output     string
	Error      string
	Attempts   int
	StartedAt  time.Time
	FinishedAt time.Time
	Duration   time.Duration
}

// Dispatcher accepts work without waiting for it. *worker.Pool satisfies it
// through the adapter in cmd/server.
//
// Contract, because the router records a task as in flight before calling it:
//   - a nil error means the task is queued and will report exactly one Result;
//   - a non-nil error means the task is NOT queued (the router then discards its
//     in-flight entry, so a dispatcher that enqueues and still returns an error
//     would leave work running with no bookkeeping);
//   - the returned id must equal task.ID: the router assigned it, and the result
//     is correlated by it.
type Dispatcher interface {
	Dispatch(ctx context.Context, task Task) (string, error)
	Close()
}

// Notifier delivers a short human-facing message back to a channel. Nil means
// notifications are off; the result still lands in the shared context.
type Notifier interface {
	Notify(ctx context.Context, channel string, text string) error
}

// Handled describes what Handle did with one event. Duplicate is true for an
// event id already seen, in which case nothing was dispatched and TaskIDs is
// empty.
type Handled struct {
	Duplicate bool
	TaskIDs   []string
	// Filtered reports that the first-stage screen rejected the event as noise.
	// Nothing was recorded and nothing was dispatched.
	Filtered bool
	// FilterReason explains a filtered verdict for the sender's logs.
	FilterReason string
	// CacheHit reports that the event was answered from the semantic cache: no
	// decision and no worker ran.
	CacheHit bool
	// Clarification carries the message sent when an event reached the router but
	// lacked the evidence a repro task needs.
	Clarification string
	// DedupeLayer names the cost layer that short-circuited the event:
	// "transport", "semantic", "filtered_replay" or "budget". Empty when the event
	// was processed normally.
	DedupeLayer string
}

// Errors the gateway maps to HTTP status codes.
var (
	// ErrUnauthorized means the channel signature could not be verified, or
	// no secret is configured for that channel.
	ErrUnauthorized = errors.New("router: signature verification failed")
	// ErrBadRequest means the payload could not be decoded into an event.
	ErrBadRequest = errors.New("router: invalid event payload")
	// ErrUnknownChannel means no channel is registered under that name.
	ErrUnknownChannel = errors.New("router: unknown channel")
	// ErrInvalidTask means a decision could not be dispatched at all.
	ErrInvalidTask = errors.New("router: invalid task decision")
)

// normalizeEvent fills the fields a channel may legitimately leave empty. An
// event without an id gets a synthetic one so deduplication still has a key.
//
// The synthetic key never uses the sender: one sender raises many unrelated
// events, and a sender-derived key would make every later delivery look like a
// redelivery. It hashes the payload with the arrival second instead, which keeps
// an immediate retry deduplicated without collapsing two same-text messages sent
// at different times.
func normalizeEvent(ev ChannelEvent, now time.Time) ChannelEvent {
	ev.Channel = strings.TrimSpace(ev.Channel)
	if ev.Channel == "" {
		ev.Channel = "unknown"
	}
	ev.ID = strings.TrimSpace(ev.ID)
	ev.SourceID = strings.TrimSpace(ev.SourceID)
	if ev.ID == "" {
		arrived := ev.ReceivedAt
		if arrived.IsZero() {
			arrived = now
		}
		sum := sha256.Sum256([]byte(ev.Channel + "\x00" + ev.Actor + "\x00" + ev.Subject + "\x00" + ev.Body))
		ev.ID = fmt.Sprintf("%s-%s-%d", ev.Channel, hex.EncodeToString(sum[:8]), arrived.UTC().Unix())
		if ev.Metadata == nil {
			ev.Metadata = map[string]string{}
		}
		ev.Metadata["dedupe"] = "synthetic"
	}
	if ev.ReceivedAt.IsZero() {
		ev.ReceivedAt = now.UTC()
	}
	if ev.Metadata == nil {
		ev.Metadata = map[string]string{}
	}
	if ev.Kind == "" {
		ev.Kind = Classify(ev)
	}
	return ev
}
