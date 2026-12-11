package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"sync"
	"time"
)

// This file holds the two cheap duplicate layers that sit ahead of any model call.
//
//	L1 byte fingerprint  — the same delivery arriving twice (a provider resend)
//	L2 filtered marker   — an event a triage already judged as noise
//
// They are deliberately separate tables: L1 answers "did I already accept this
// exact bytes", L2 answers "did I already decide this content is not worth work".
// L2 must outlive L1 by a lot, because a provider retry ladder outlives its own
// transport window while a triage verdict stays true for much longer.

// Fingerprint is the byte-level identity of one event.
//
// It is derived from the transport facts that make a delivery the same delivery:
// the channel, the content, and the session it belongs to. The event id is NOT
// part of it — a resend from a provider that does not set ids would otherwise
// look new every time, which is exactly the duplicate these layers exist for.
type Fingerprint string

// FingerprintOf derives the byte fingerprint of an event.
//
// Actor is included on purpose: two people reporting the same stack trace are two
// reports a human may want answered separately, while one person's resend is not.
// The permission scope is included for the same reason: the same content under two
// tenants is two events, and deduplicating across them would be a leak, not a
// saving.
func FingerprintOf(ev ChannelEvent, scope string) Fingerprint {
	sum := sha256.New()
	// Separate fields with a byte that cannot appear in any of them, so
	// "a"+"bc" and "ab"+"c" cannot collide.
	sum.Write([]byte(strings.ToLower(strings.TrimSpace(ev.Channel))))
	sum.Write([]byte{0})
	sum.Write([]byte(strings.ToLower(strings.TrimSpace(ev.Actor))))
	sum.Write([]byte{0})
	sum.Write([]byte(strings.TrimSpace(scope)))
	sum.Write([]byte{0})
	sum.Write([]byte(strings.TrimSpace(sessionScopeOf(ev))))
	sum.Write([]byte{0})
	sum.Write([]byte(normalizeContent(ev.Subject)))
	sum.Write([]byte{0})
	sum.Write([]byte(normalizeContent(ev.Body)))
	return Fingerprint(hex.EncodeToString(sum.Sum(nil)[:16]))
}

// sessionScopeOf reads the session an event belongs to. Events from a provider
// carry it in metadata; an interactive event carries it under "session_id".
func sessionScopeOf(ev ChannelEvent) string {
	if session := strings.TrimSpace(ev.Metadata["session_id"]); session != "" {
		return session
	}
	return strings.TrimSpace(ev.Metadata["thread_id"])
}

// normalizeContent collapses whitespace so a re-wrapped resend hashes the same.
// It does not lowercase the body: casing carries meaning in code and logs.
func normalizeContent(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// fingerprintTable is a bounded, TTL'd set of fingerprints. Both duplicate layers
// use it with different windows.
type fingerprintTable struct {
	mu      sync.Mutex
	entries map[Fingerprint]time.Time
	order   []Fingerprint
	ttl     time.Duration
	max     int
	now     func() time.Time
}

func newFingerprintTable(ttl time.Duration, max int, now func() time.Time) *fingerprintTable {
	if ttl <= 0 {
		ttl = time.Minute
	}
	if max <= 0 {
		max = 8192
	}
	if now == nil {
		now = time.Now
	}
	return &fingerprintTable{
		entries: make(map[Fingerprint]time.Time),
		ttl:     ttl,
		max:     max,
		now:     now,
	}
}

// has reports whether the fingerprint is live. It never mutates recency: a
// duplicate lookup should not extend the window, or a forever-retrying sender
// would keep its own duplicate alive indefinitely.
func (t *fingerprintTable) has(fp Fingerprint) bool {
	if t == nil || fp == "" {
		return false
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	seen, ok := t.entries[fp]
	if !ok {
		return false
	}
	if now.Sub(seen) > t.ttl {
		delete(t.entries, fp)
		return false
	}
	return true
}

// remember records a fingerprint, evicting the oldest when over capacity.
func (t *fingerprintTable) remember(fp Fingerprint) {
	if t == nil || fp == "" {
		return
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.entries[fp]; !exists {
		t.order = append(t.order, fp)
	}
	t.entries[fp] = now
	for len(t.order) > t.max {
		oldest := t.order[0]
		t.order = t.order[1:]
		// Only delete when the entry was not refreshed since it was queued.
		if stamped, ok := t.entries[oldest]; ok && now.Sub(stamped) >= 0 {
			delete(t.entries, oldest)
		}
	}
}

// len reports the live entry count (status and tests).
func (t *fingerprintTable) len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// DedupeOptions configures the two cheap duplicate layers.
type DedupeOptions struct {
	// ByteTTL is the transport-duplicate window (L1). Default 5m: a provider's
	// retry ladder is seconds to minutes, not hours.
	ByteTTL time.Duration
	// FilteredTTL is the triage-verdict window (L2). Default 24h: a verdict that
	// an event is noise does not become false when the provider retries later.
	FilteredTTL time.Duration
	// MaxEntries bounds each table. Default 8192.
	MaxEntries int
	// SemanticEnabled turns on the embedding-based duplicate layer (L4).
	SemanticEnabled bool
	// SemanticTTL is how long a semantic duplicate stays remembered. Default 1h:
	// long enough to catch a rephrased resend, short enough that a genuinely
	// recurring problem is handled again tomorrow.
	SemanticTTL time.Duration
	// SemanticSimilarity is the cosine threshold. Default 0.97: paraphrase-level
	// agreement, not merely "the same topic".
	SemanticSimilarity float64
	// Now is injectable for tests.
	Now func() time.Time
}

// dedupeLayers holds the state of the cheap duplicate layers.
type dedupeLayers struct {
	bytes    *fingerprintTable
	filtered *fingerprintTable
	semantic *semanticFingerprintTable
}

func newDedupeLayers(opts DedupeOptions) *dedupeLayers {
	byteTTL := opts.ByteTTL
	if byteTTL <= 0 {
		byteTTL = 5 * time.Minute
	}
	filteredTTL := opts.FilteredTTL
	if filteredTTL <= 0 {
		filteredTTL = 24 * time.Hour
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 8192
	}
	layers := &dedupeLayers{
		bytes:    newFingerprintTable(byteTTL, maxEntries, opts.Now),
		filtered: newFingerprintTable(filteredTTL, maxEntries, opts.Now),
	}
	if opts.SemanticEnabled {
		semanticTTL := opts.SemanticTTL
		if semanticTTL <= 0 {
			semanticTTL = time.Hour
		}
		similarity := opts.SemanticSimilarity
		if similarity <= 0 || similarity > 1 {
			similarity = 0.97
		}
		now := opts.Now
		if now == nil {
			now = time.Now
		}
		layers.semantic = &semanticFingerprintTable{
			ttl:        semanticTTL,
			similarity: similarity,
			max:        maxEntries,
			now:        now,
		}
	}
	return layers
}

// semanticFingerprint is one remembered embedding and what it was decided to be.
type semanticFingerprint struct {
	vector    []float64
	scope     string
	filtered  bool
	createdAt time.Time
}

// semanticFingerprintTable is L4: near-identical content under the same permission
// scope. It stores only the decision, never a result, so it cannot leak an answer.
type semanticFingerprintTable struct {
	mu         sync.Mutex
	entries    []semanticFingerprint
	ttl        time.Duration
	similarity float64
	max        int
	now        func() time.Time
}

// lookup returns the remembered verdict for a near-identical vector.
func (t *semanticFingerprintTable) lookup(vector []float64, scope string) (filtered bool, hit bool) {
	if t == nil || len(vector) == 0 {
		return false, false
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	kept := t.entries[:0]
	for _, entry := range t.entries {
		if now.Sub(entry.createdAt) > t.ttl {
			continue
		}
		kept = append(kept, entry)
	}
	t.entries = kept

	for _, entry := range t.entries {
		if entry.scope != scope || len(entry.vector) != len(vector) {
			continue
		}
		if cosine(vector, entry.vector) >= t.similarity {
			return entry.filtered, true
		}
	}
	return false, false
}

// remember stores one verdict.
func (t *semanticFingerprintTable) remember(vector []float64, scope string, filtered bool) {
	if t == nil || len(vector) == 0 {
		return
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = append(t.entries, semanticFingerprint{
		vector:    append([]float64(nil), vector...),
		scope:     scope,
		filtered:  filtered,
		createdAt: now,
	})
	for len(t.entries) > t.max {
		t.entries = t.entries[1:]
	}
}

// len reports the entry count (tests).
func (t *semanticFingerprintTable) len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// clamp01 bounds a ratio.
func clamp01(value float64) float64 {
	if math.IsNaN(value) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// contextOrBackground keeps a nil context from panicking in helpers.
func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
