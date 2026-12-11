// Package observability collects structured runtime measurements: what the agent did,
// what it cost, and which controls acted.
//
// The distinction from a log line matters. A log tells you one call happened; these
// counters tell you that a tool fails 30% of the time, that one session spent four
// times the median, and that a guard has never blocked anything since it was deployed.
package observability

import (
	"sort"
	"sync"
	"time"
)

// ToolCall is one observed tool invocation.
type ToolCall struct {
	SessionID string
	// Agent names the layer that called the tool (main agent, worker, sub-agent).
	Agent string
	Name  string
	Input string
	// Output is truncated by the collector: an aggregate view needs the shape of the
	// answer, not the whole file it printed.
	Output   string
	Error    string
	Started  time.Time
	Duration time.Duration
	// Truncated records that the collector shortened the payload.
	Truncated bool
}

// ToolStats is the aggregate for one tool name.
type ToolStats struct {
	Calls         int64
	Errors        int64
	TotalDuration time.Duration
	MaxDuration   time.Duration
	// LastError keeps the most recent failure, so a dashboard shows a cause and not
	// only a count.
	LastError string
}

// AverageDuration is the mean call duration.
func (s ToolStats) AverageDuration() time.Duration {
	if s.Calls == 0 {
		return 0
	}
	return s.TotalDuration / time.Duration(s.Calls)
}

// ErrorRate is errors/calls.
func (s ToolStats) ErrorRate() float64 {
	if s.Calls == 0 {
		return 0
	}
	return float64(s.Errors) / float64(s.Calls)
}

// SessionStats is the per-session cost and latency register. It is what makes "this
// session spent 12× the median" an answerable question.
type SessionStats struct {
	Tokens     int64
	CostMicros int64
	Turns      int64
	ToolCalls  int64
	Errors     int64
	Latency    time.Duration
	MaxLatency time.Duration
	UpdatedAt  time.Time
}

// AverageLatency is the mean per-turn latency.
func (s SessionStats) AverageLatency() time.Duration {
	if s.Turns == 0 {
		return 0
	}
	return s.Latency / time.Duration(s.Turns)
}

// RuleStats is one hook/guard rule's behaviour: how often it was consulted and how
// often it blocked. A rule that fires but never blocks is dead weight; a rule that
// blocks too often is a false-positive source. Both are visible here and nowhere else.
type RuleStats struct {
	Triggers int64
	Blocked  int64
}

// BlockRate is blocked/triggers.
func (s RuleStats) BlockRate() float64 {
	if s.Triggers == 0 {
		return 0
	}
	return float64(s.Blocked) / float64(s.Triggers)
}

// Snapshot is a consistent read of every counter.
type Snapshot struct {
	Tools    map[string]ToolStats
	Sessions map[string]SessionStats
	Rules    map[string]RuleStats
	TakenAt  time.Time
}

// Collector accumulates the measurements. It is safe for concurrent use: tool calls
// arrive from several worker goroutines at once.
type Collector struct {
	mu sync.Mutex

	tools    map[string]*ToolStats
	sessions map[string]*SessionStats
	rules    map[string]*RuleStats

	// recent keeps a bounded tail of individual calls: enough to debug "what did it
	// actually do", bounded so a long run cannot grow it without limit.
	recent    []ToolCall
	maxRecent int
	// maxPayload bounds one stored input/output string.
	maxPayload int
	// redact scrubs secrets from stored payloads. Nil means "store as-is", which is
	// only acceptable when the caller already redacted.
	redact func(string) string
	now    func() time.Time
}

// Options configures a Collector.
type Options struct {
	// MaxRecent is how many individual calls are kept (default 256).
	MaxRecent int
	// MaxPayloadBytes bounds one stored input/output (default 2 KiB).
	MaxPayloadBytes int
	// Redact scrubs secrets; a tool argument may legitimately contain a token.
	Redact func(string) string
	// Now is injectable for tests.
	Now func() time.Time
}

const (
	defaultMaxRecent  = 256
	defaultMaxPayload = 2 << 10
)

// New builds a collector.
func New(opts Options) *Collector {
	maxRecent := opts.MaxRecent
	if maxRecent <= 0 {
		maxRecent = defaultMaxRecent
	}
	maxPayload := opts.MaxPayloadBytes
	if maxPayload <= 0 {
		maxPayload = defaultMaxPayload
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Collector{
		tools:      make(map[string]*ToolStats),
		sessions:   make(map[string]*SessionStats),
		rules:      make(map[string]*RuleStats),
		maxRecent:  maxRecent,
		maxPayload: maxPayload,
		redact:     opts.Redact,
		now:        now,
	}
}

// ObserveToolCall records one call: its input, output, duration and error.
func (c *Collector) ObserveToolCall(call ToolCall) {
	if c == nil {
		return
	}
	call.Input, call.Truncated = c.payload(call.Input)
	var outputTruncated bool
	call.Output, outputTruncated = c.payload(call.Output)
	call.Truncated = call.Truncated || outputTruncated
	if call.Started.IsZero() {
		call.Started = c.now()
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	stats, ok := c.tools[call.Name]
	if !ok {
		stats = &ToolStats{}
		c.tools[call.Name] = stats
	}
	stats.Calls++
	if call.Error != "" {
		stats.Errors++
		stats.LastError = call.Error
	}
	stats.TotalDuration += call.Duration
	if call.Duration > stats.MaxDuration {
		stats.MaxDuration = call.Duration
	}

	if call.SessionID != "" {
		session, ok := c.sessions[call.SessionID]
		if !ok {
			session = &SessionStats{}
			c.sessions[call.SessionID] = session
		}
		session.ToolCalls++
		if call.Error != "" {
			session.Errors++
		}
		session.UpdatedAt = c.now()
	}

	c.recent = append(c.recent, call)
	if len(c.recent) > c.maxRecent {
		c.recent = c.recent[len(c.recent)-c.maxRecent:]
	}
}

// ObserveSession records one turn's usage and latency.
func (c *Collector) ObserveSession(sessionID string, tokens, costMicros int64, latency time.Duration) {
	if c == nil || sessionID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stats, ok := c.sessions[sessionID]
	if !ok {
		stats = &SessionStats{}
		c.sessions[sessionID] = stats
	}
	stats.Tokens += tokens
	stats.CostMicros += costMicros
	stats.Turns++
	stats.Latency += latency
	if latency > stats.MaxLatency {
		stats.MaxLatency = latency
	}
	stats.UpdatedAt = c.now()
}

// ObserveRule records that a hook rule was consulted, and whether it blocked.
func (c *Collector) ObserveRule(ruleID string, blocked bool) {
	if c == nil || ruleID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stats, ok := c.rules[ruleID]
	if !ok {
		stats = &RuleStats{}
		c.rules[ruleID] = stats
	}
	stats.Triggers++
	if blocked {
		stats.Blocked++
	}
}

// Snapshot returns a copy of every counter.
func (c *Collector) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	snapshot := Snapshot{
		Tools:    make(map[string]ToolStats, len(c.tools)),
		Sessions: make(map[string]SessionStats, len(c.sessions)),
		Rules:    make(map[string]RuleStats, len(c.rules)),
		TakenAt:  c.now(),
	}
	for name, stats := range c.tools {
		snapshot.Tools[name] = *stats
	}
	for id, stats := range c.sessions {
		snapshot.Sessions[id] = *stats
	}
	for id, stats := range c.rules {
		snapshot.Rules[id] = *stats
	}
	return snapshot
}

// RecentToolCalls returns the retained call tail, oldest first.
func (c *Collector) RecentToolCalls() []ToolCall {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ToolCall, len(c.recent))
	copy(out, c.recent)
	return out
}

// ExpensiveSessions returns the sessions ordered by cost, most expensive first, which
// is the review order for "who is spending our budget".
func (c *Collector) ExpensiveSessions(limit int) []SessionSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	samples := make([]SessionSample, 0, len(c.sessions))
	for id, stats := range c.sessions {
		samples = append(samples, SessionSample{SessionID: id, Stats: *stats})
	}
	c.mu.Unlock()

	sort.Slice(samples, func(a, b int) bool { return samples[a].Stats.CostMicros > samples[b].Stats.CostMicros })
	if limit > 0 && len(samples) > limit {
		samples = samples[:limit]
	}
	return samples
}

// SessionSample pairs a session id with its stats.
type SessionSample struct {
	SessionID string
	Stats     SessionStats
}

// payload redacts and truncates one stored string.
func (c *Collector) payload(value string) (string, bool) {
	if c.redact != nil {
		value = c.redact(value)
	}
	if len(value) <= c.maxPayload {
		return value, false
	}
	// Cut on a rune boundary so the stored payload stays valid UTF-8.
	cut := c.maxPayload
	for cut > 0 && (value[cut]&0xC0) == 0x80 {
		cut--
	}
	return value[:cut] + "…", true
}
