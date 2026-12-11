package router

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// SharedContext is the router's global, thread-safe working memory: the events
// it has seen, the tasks still in flight, the results that came back, and a
// free-form note. Every decision is made against Snapshot() rather than against
// the individual event alone, so a worker can see what is already running.
type SharedContext struct {
	mu sync.Mutex

	maxEvents    int
	maxCompleted int
	maxSeen      int

	events     []ChannelEvent
	completed  []Result
	active     map[string]Task
	activeList []string
	seen       map[string]struct{}
	seenList   []string
	note       string
}

// Limits for the bounded parts of the context. Events and results are what a
// decision reads, so they stay small; the dedupe window is larger because it
// only needs to outlive a webhook provider's retry horizon.
const (
	defaultMaxEvents    = 50
	defaultMaxCompleted = 50
	defaultMaxSeen      = 1024
)

// NewSharedContext returns a context with the default limits.
func NewSharedContext() *SharedContext {
	return NewSharedContextWithLimit(defaultMaxEvents)
}

// NewSharedContextWithLimit returns a context keeping the last maxEvents events.
// A non-positive limit falls back to the default.
func NewSharedContextWithLimit(maxEvents int) *SharedContext {
	if maxEvents <= 0 {
		maxEvents = defaultMaxEvents
	}
	return &SharedContext{
		maxEvents:    maxEvents,
		maxCompleted: defaultMaxCompleted,
		maxSeen:      defaultMaxSeen,
		active:       make(map[string]Task),
		seen:         make(map[string]struct{}),
	}
}

// maxStoredEventBodyBytes caps the event body kept in memory. A webhook body may
// be up to 1 MiB, and the snapshot only ever renders a couple of hundred runes
// of it, so keeping the whole text for 50 events is pure waste.
const maxStoredEventBodyBytes = 8 << 10

// RecordEvent appends one event, dropping the oldest beyond the limit.
func (c *SharedContext) RecordEvent(ev ChannelEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxEvents <= 0 {
		return
	}
	if len(ev.Body) > maxStoredEventBodyBytes {
		ev.Body = ev.Body[:maxStoredEventBodyBytes] + "…"
	}
	c.events = append(c.events, ev)
	if len(c.events) > c.maxEvents {
		c.events = append(c.events[:0], c.events[len(c.events)-c.maxEvents:]...)
	}
}

// StartTask records a dispatched task as in flight.
func (c *SharedContext) StartTask(task Task) {
	if task.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.active[task.ID]; !exists {
		c.activeList = append(c.activeList, task.ID)
	}
	c.active[task.ID] = task
}

// FinishTask moves a task out of the in-flight set and into the recent results,
// returning the task that was recorded for it (the zero value when unknown) so
// the caller knows which channel the result belongs to.
func (c *SharedContext) FinishTask(result Result) Task {
	c.mu.Lock()
	defer c.mu.Unlock()

	task := c.active[result.TaskID]
	delete(c.active, result.TaskID)
	for i, id := range c.activeList {
		if id == result.TaskID {
			c.activeList = append(c.activeList[:i], c.activeList[i+1:]...)
			break
		}
	}

	c.completed = append(c.completed, result)
	if len(c.completed) > c.maxCompleted {
		c.completed = append(c.completed[:0], c.completed[len(c.completed)-c.maxCompleted:]...)
	}
	return task
}

// AbandonTask drops an in-flight task that will never report a result, so a
// dispatch failure cannot leave a phantom entry in the snapshot.
func (c *SharedContext) AbandonTask(taskID string) {
	if taskID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.active[taskID]; !exists {
		return
	}
	delete(c.active, taskID)
	for i, id := range c.activeList {
		if id == taskID {
			c.activeList = append(c.activeList[:i], c.activeList[i+1:]...)
			break
		}
	}
}

// AddNote replaces the free-form operator note included in every snapshot.
func (c *SharedContext) AddNote(note string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.note = strings.TrimSpace(note)
}

// IsDuplicate reports whether eventID was already seen, registering it the
// first time. An empty id cannot be deduplicated and is never a duplicate.
func (c *SharedContext) IsDuplicate(eventID string) bool {
	if strings.TrimSpace(eventID) == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, seen := c.seen[eventID]; seen {
		return true
	}
	c.seen[eventID] = struct{}{}
	c.seenList = append(c.seenList, eventID)
	if len(c.seenList) > c.maxSeen {
		oldest := c.seenList[0]
		c.seenList = c.seenList[1:]
		delete(c.seen, oldest)
	}
	return false
}

// Forget releases eventID from the dedupe window. The router calls it when a
// delivery was accepted but no task could be queued: the sender is told to
// retry, and that retry must not be mistaken for a redelivery of work already
// done. Releasing is narrow on purpose — only a delivery that produced nothing
// is forgotten.
func (c *SharedContext) Forget(eventID string) {
	if strings.TrimSpace(eventID) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, seen := c.seen[eventID]; !seen {
		return
	}
	delete(c.seen, eventID)
	for i, id := range c.seenList {
		if id == eventID {
			c.seenList = append(c.seenList[:i], c.seenList[i+1:]...)
			break
		}
	}
}

// Snapshot renders the context as a compact plain-text briefing for a decision
// model. The format is stable because tests and operators both read it.
func (c *SharedContext) Snapshot() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	var b strings.Builder
	b.WriteString("shared context\n")
	if c.note != "" {
		fmt.Fprintf(&b, "note: %s\n", c.note)
	}
	fmt.Fprintf(&b, "in flight: %d\n", len(c.active))
	if len(c.activeList) > 0 {
		b.WriteString("active tasks:\n")
		for _, id := range c.activeList {
			task := c.active[id]
			fmt.Fprintf(&b, "- %s kind=%s channel=%s\n", id, task.Kind, task.Channel)
		}
	}
	if len(c.events) > 0 {
		b.WriteString("recent events:\n")
		for _, ev := range c.events {
			fmt.Fprintf(&b, "- [%s] %s/%s: %s (%s)\n",
				ev.ReceivedAt.UTC().Format(time.RFC3339),
				ev.Channel,
				truncate(singleLine(ev.Actor), 40),
				truncate(singleLine(eventSummary(ev)), 200),
				ev.ID,
			)
		}
	}
	if len(c.completed) > 0 {
		b.WriteString("recent results:\n")
		for _, result := range c.completed {
			fmt.Fprintf(&b, "- %s kind=%s status=%s attempts=%d duration=%s %s\n",
				result.TaskID,
				result.Kind,
				result.Status,
				result.Attempts,
				result.Duration.Round(time.Millisecond),
				truncate(singleLine(firstNonEmpty(result.Error, result.Output)), 160),
			)
		}
	}
	return b.String()
}

// eventSummary prefers the subject and falls back to the body.
func eventSummary(ev ChannelEvent) string {
	if strings.TrimSpace(ev.Subject) != "" {
		return ev.Subject
	}
	return ev.Body
}

// firstNonEmpty returns the first non-blank string.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// singleLine collapses whitespace so one event cannot break the line layout.
func singleLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// truncate shortens text to at most limit runes, marking the cut.
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}
