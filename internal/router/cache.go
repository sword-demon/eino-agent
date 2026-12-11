package router

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"
)

// Embedder turns text into a vector for similarity matching. It is the same
// capability the RAG pipeline uses, but declared here as a one-method interface so
// the router stays free of the retrieval package.
type Embedder interface {
	EmbedStrings(ctx context.Context, texts []string) ([][]float64, error)
}

// CacheOptions configures a SemanticCache.
type CacheOptions struct {
	// MaxEntries bounds the cache. Zero uses the default of 512.
	MaxEntries int
	// TTL is how long an entry stays usable. Zero uses 24h.
	TTL time.Duration
	// Similarity is the cosine threshold for a hit (0..1). Zero uses 0.95:
	// paraphrases of one report clear it, unrelated reports do not.
	Similarity float64
	// Now is injectable for tests.
	Now func() time.Time
}

const (
	defaultCacheEntries    = 512
	defaultCacheTTL        = 24 * time.Hour
	defaultCacheSimilarity = 0.95
)

// cacheEntry is one cached result plus the vector and versions it was stored
// under.
type cacheEntry struct {
	result            Result
	vector            []float64
	modelVersion      string
	permissionVersion string
	createdAt         time.Time
	lastUsed          time.Time
	text              string
}

// SemanticCache is an in-memory, process-local cache of task results keyed by
// vector similarity.
//
// It exists to avoid paying for a paraphrase of a report that was already
// handled. Two versions travel with every entry and must match on lookup:
// ModelVersion, because a result produced by a different model is not the same
// answer, and PermissionVersion, because reusing an answer across a permission
// change would leak what the new caller may not see.
//
// Storage is deliberately in-process and non-persistent: the cache is a cost
// optimization, so losing it on restart costs money but never correctness, and
// keeping it out of SQLite keeps a wrong entry's blast radius to one process.
type SemanticCache struct {
	mu         sync.Mutex
	entries    []*cacheEntry
	maxEntries int
	ttl        time.Duration
	similarity float64
	now        func() time.Time
}

// NewSemanticCache builds a cache. A nil-safe zero value is not usable; callers
// use this constructor or the returned value of it.
func NewSemanticCache(opts CacheOptions) *SemanticCache {
	cache := &SemanticCache{
		maxEntries: opts.MaxEntries,
		ttl:        opts.TTL,
		similarity: opts.Similarity,
		now:        opts.Now,
	}
	if cache.maxEntries <= 0 {
		cache.maxEntries = defaultCacheEntries
	}
	if cache.ttl <= 0 {
		cache.ttl = defaultCacheTTL
	}
	if cache.similarity <= 0 || cache.similarity > 1 {
		cache.similarity = defaultCacheSimilarity
	}
	if cache.now == nil {
		cache.now = time.Now
	}
	return cache
}

// Lookup finds the closest entry above the similarity threshold whose versions
// both match. A hit also refreshes the entry's recency, because a report that
// keeps coming back is the one worth keeping.
func (c *SemanticCache) Lookup(ctx context.Context, vector []float64, modelVersion, permissionVersion string) (Result, bool) {
	if c == nil || len(vector) == 0 {
		return Result{}, false
	}
	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictExpiredLocked(now)

	best := -1
	bestScore := c.similarity
	for index := 0; index < len(c.entries); index++ {
		entry := c.entries[index]
		if now.Sub(entry.createdAt) > c.ttl {
			continue
		}
		// Versions must match exactly. A mismatched entry is skipped rather
		// than compared: the point of the version fields is that a result
		// produced under other conditions is not reusable at all.
		if entry.modelVersion != modelVersion || entry.permissionVersion != permissionVersion {
			continue
		}
		if len(entry.vector) != len(vector) {
			continue
		}
		score := cosine(vector, entry.vector)
		if score >= bestScore {
			best = index
			bestScore = score
		}
	}
	if best < 0 {
		return Result{}, false
	}
	entry := c.entries[best]
	entry.lastUsed = now
	return entry.result, true
}

// LookupExact answers a byte-identical report without touching the embedder.
//
// This is the zero-model-call path: the same text repeated (a webhook retried
// after the dedupe window, a user pasting the same error again) is answered from
// memory. Vector matching is only needed for paraphrases, which cost exactly one
// embedding and no generation.
func (c *SemanticCache) LookupExact(ctx context.Context, text, modelVersion, permissionVersion string) (Result, bool) {
	if c == nil || strings.TrimSpace(text) == "" {
		return Result{}, false
	}
	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictExpiredLocked(now)

	for _, entry := range c.entries {
		if now.Sub(entry.createdAt) > c.ttl {
			continue
		}
		if entry.modelVersion != modelVersion || entry.permissionVersion != permissionVersion {
			continue
		}
		if entry.text != text {
			continue
		}
		entry.lastUsed = now
		return entry.result, true
	}
	return Result{}, false
}

// Store records one result. A byte-identical input under the same versions
// replaces the previous entry rather than duplicating it; two different reports
// that merely embed alike are kept side by side.
func (c *SemanticCache) Store(ctx context.Context, vector []float64, result Result, modelVersion, permissionVersion, text string) {
	if c == nil || len(vector) == 0 {
		return
	}
	now := c.now()

	c.mu.Lock()
	defer c.mu.Unlock()

	c.evictExpiredLocked(now)
	for index, entry := range c.entries {
		// Replace only a byte-identical input. Two different reports that embed
		// almost identically are still two reports: overwriting one with the other
		// would silently destroy a real exact-match entry.
		if entry.modelVersion == modelVersion && entry.permissionVersion == permissionVersion && entry.text == text {
			c.entries[index].result = result
			c.entries[index].lastUsed = now
			c.entries[index].createdAt = now
			return
		}
	}

	entry := &cacheEntry{
		result:            result,
		vector:            append([]float64(nil), vector...),
		modelVersion:      modelVersion,
		permissionVersion: permissionVersion,
		createdAt:         now,
		lastUsed:          now,
		text:              text,
	}
	c.entries = append(c.entries, entry)
	for len(c.entries) > c.maxEntries {
		c.evictOldestLocked()
	}
}

// Len reports the number of live entries (tests and status endpoints).
func (c *SemanticCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictExpiredLocked(c.now())
	return len(c.entries)
}

// evictExpiredLocked drops entries past their TTL. TTL matters more than size
// here: the cache is meant to catch a report that recurs within a day, not to
// become a permanent answer store.
func (c *SemanticCache) evictExpiredLocked(now time.Time) {
	kept := c.entries[:0]
	for _, entry := range c.entries {
		if now.Sub(entry.createdAt) > c.ttl {
			continue
		}
		kept = append(kept, entry)
	}
	c.entries = kept
}

// evictOldestLocked removes the least recently used entry.
func (c *SemanticCache) evictOldestLocked() {
	if len(c.entries) == 0 {
		return
	}
	oldest := 0
	for index, entry := range c.entries {
		if entry.lastUsed.Before(c.entries[oldest].lastUsed) {
			oldest = index
		}
	}
	c.entries = append(c.entries[:oldest], c.entries[oldest+1:]...)
}

// cosine returns the cosine similarity of two equal-length vectors.
func cosine(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for index := range a {
		dot += a[index] * b[index]
		normA += a[index] * a[index]
		normB += b[index] * b[index]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
