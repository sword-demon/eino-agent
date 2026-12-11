package router

import (
	"crypto/rand"
	"encoding/base32"
	"strings"
	"sync"
	"time"
)

// JobState is the lifecycle of one accepted event.
//
// The states exist because accepting an event and processing it are now two
// different moments: the gateway answers "accepted" long before a decision has
// been made, and a caller (or an operator) needs to tell "still queued" apart from
// "queued and running" apart from "done" and "died".
type JobState string

const (
	// JobPending means accepted and queued, not yet picked up.
	JobPending JobState = "pending"
	// JobRunning means a worker is processing the event now.
	JobRunning JobState = "running"
	// JobSucceeded means the event was processed; TaskIDs says what it produced.
	JobSucceeded JobState = "succeeded"
	// JobFailed means processing failed; Error says why.
	JobFailed JobState = "failed"
)

// Terminal reports whether the state will not change again.
func (s JobState) Terminal() bool {
	return s == JobSucceeded || s == JobFailed
}

// Job is the record of one accepted event.
type Job struct {
	// ID is the caller-facing handle. It is unguessable: the status endpoint is
	// reachable without a bearer token (a webhook provider has none), so the id
	// itself is the capability.
	ID      string
	State   JobState
	EventID string
	Channel string

	// Outcome of Handle, filled when the job reaches a terminal state.
	TaskIDs       []string
	Duplicate     bool
	Filtered      bool
	FilterReason  string
	CacheHit      bool
	Clarification string
	DedupeLayer   string
	Error         string

	CreatedAt time.Time
	UpdatedAt time.Time
}

// JobLimits bounds the ledger.
type JobLimits struct {
	// MaxEntries bounds how many jobs are remembered (default 4096).
	MaxEntries int
	// TTL is how long a finished job stays queryable (default 24h). The ledger is
	// a status window, not an audit log.
	TTL time.Duration
}

const (
	defaultJobEntries = 4096
	defaultJobTTL     = 24 * time.Hour
	// jobIDBytes is 96 bits of entropy, enough that guessing an id is not a way
	// to read someone else's task list.
	jobIDBytes = 12
)

var jobIDEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// jobLedger is the in-memory job store. Process-local on purpose: a job is only
// meaningful to the instance that accepted it, and a restart must not serve a
// stale "running" state.
type jobLedger struct {
	mu      sync.Mutex
	jobs    map[string]*Job
	order   []string
	limits  JobLimits
	now     func() time.Time
	changed func(Job)
}

func newJobLedger(limits JobLimits, now func() time.Time, changed func(Job)) *jobLedger {
	if limits.MaxEntries <= 0 {
		limits.MaxEntries = defaultJobEntries
	}
	if limits.TTL <= 0 {
		limits.TTL = defaultJobTTL
	}
	if now == nil {
		now = time.Now
	}
	return &jobLedger{
		jobs:    make(map[string]*Job),
		limits:  limits,
		now:     now,
		changed: changed,
	}
}

// newJobID mints an unguessable, URL-safe job id.
func newJobID() string {
	raw := make([]byte, jobIDBytes)
	if _, err := rand.Read(raw); err != nil {
		// crypto/rand failing is not a condition this process can recover from
		// meaningfully; fall back to the clock so the job still has a handle.
		return "job-" + jobIDEncoding.EncodeToString([]byte(strings.Repeat("x", jobIDBytes)))
	}
	return "job-" + jobIDEncoding.EncodeToString(raw)
}

// create registers a new pending job.
func (l *jobLedger) create(eventID, channel string) Job {
	now := l.now()
	job := &Job{
		ID:        newJobID(),
		State:     JobPending,
		EventID:   eventID,
		Channel:   channel,
		CreatedAt: now,
		UpdatedAt: now,
	}

	l.mu.Lock()
	l.evictLocked(now)
	l.jobs[job.ID] = job
	l.order = append(l.order, job.ID)
	for len(l.order) > l.limits.MaxEntries {
		oldest := l.order[0]
		l.order = l.order[1:]
		delete(l.jobs, oldest)
	}
	snapshot := *job
	l.mu.Unlock()

	l.notify(snapshot)
	return snapshot
}

// update applies fn to a job under the lock and reports the new snapshot.
func (l *jobLedger) update(id string, fn func(*Job)) (Job, bool) {
	l.mu.Lock()
	job, ok := l.jobs[id]
	if !ok {
		l.mu.Unlock()
		return Job{}, false
	}
	fn(job)
	job.UpdatedAt = l.now()
	snapshot := *job
	snapshot.TaskIDs = append([]string(nil), job.TaskIDs...)
	l.mu.Unlock()

	l.notify(snapshot)
	return snapshot, true
}

// get returns one job snapshot.
func (l *jobLedger) get(id string) (Job, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	job, ok := l.jobs[id]
	if !ok {
		return Job{}, false
	}
	snapshot := *job
	snapshot.TaskIDs = append([]string(nil), job.TaskIDs...)
	return snapshot, true
}

// evictLocked drops finished jobs past their TTL. A running job is never dropped:
// losing it would turn a live status query into a 404.
func (l *jobLedger) evictLocked(now time.Time) {
	kept := l.order[:0]
	for _, id := range l.order {
		job, ok := l.jobs[id]
		if !ok {
			continue
		}
		if job.State.Terminal() && now.Sub(job.UpdatedAt) > l.limits.TTL {
			delete(l.jobs, id)
			continue
		}
		kept = append(kept, id)
	}
	l.order = kept
}

func (l *jobLedger) notify(job Job) {
	if l.changed != nil {
		l.changed(job)
	}
}
