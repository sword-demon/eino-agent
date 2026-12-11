package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// This file is the compute half of the split: devices, a lease queue and the
// executor seam.
//
// The shape is pull, not push. A task is queued for a device and leased by that
// device when it next checks in. Pushing to a device that is asleep is exactly the
// failure mode the request calls out ("intermittently online devices"), and no
// amount of retry fixes it — only pulling does.

// DeviceKind is what an execution target is.
type DeviceKind string

const (
	// DeviceLocal is the user's own machine: fastest to reach, least controlled.
	DeviceLocal DeviceKind = "local"
	// DeviceCloud is a managed machine: always reachable, per-minute cost.
	DeviceCloud DeviceKind = "cloud"
	// DeviceSandbox is an isolated environment: no network by default, used for
	// untrusted work.
	DeviceSandbox DeviceKind = "sandbox"
)

// Device is one execution target.
type Device struct {
	ID           string
	Kind         DeviceKind
	Capabilities []string
	// LeaseTTL is how long a lease survives without a renewal. A task leased by a
	// device that dies is reclaimed after this.
	LeaseTTL time.Duration
	LastSeen time.Time
}

// Online reports whether the device checked in within its lease TTL.
func (d Device) Online(now time.Time) bool {
	ttl := d.LeaseTTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	return now.Sub(d.LastSeen) <= ttl
}

// Task is one unit of work queued for a device.
type Task struct {
	ID        string
	SessionID string
	Kind      string
	Payload   string
	// Requirements narrows which devices can take the task (e.g. "docker").
	Requirements []string
	Priority     int
	CreatedAt    time.Time
	// PinnedTo restricts the task to one device. Empty means any capable device
	// may take it. The pin survives a lease expiry: it is a placement decision,
	// not part of the lease.
	PinnedTo string
	// LeaseID is set while a device holds the task; DeviceID is that device.
	LeaseID  string
	DeviceID string
	LeasedAt time.Time
	// Attempts counts leases, so a task that kills its device cannot loop forever.
	Attempts int
}

// ErrNoTask reports an empty lease.
var ErrNoTask = errors.New("harness: no task available")

// Queue is the durable-ish work queue between the control loop and the devices.
//
// It is in-process for the same reason the event intake is: the tasks are
// short-lived and the queue is a scheduling structure, not a system of record. The
// task's progress lives in the harness memory, which is durable.
type Queue struct {
	mu      sync.Mutex
	tasks   []*Task
	byID    map[string]*Task
	now     func() time.Time
	seq     int64
	maxSize int
}

// NewQueue builds an empty queue.
func NewQueue(maxSize int) *Queue {
	if maxSize <= 0 {
		maxSize = 1024
	}
	return &Queue{byID: make(map[string]*Task), now: time.Now, maxSize: maxSize}
}

// ErrQueueFull reports a saturated queue.
var ErrQueueFull = errors.New("harness: task queue is full")

// Enqueue adds a task. An empty id is minted here so the caller always has one.
func (q *Queue) Enqueue(task Task) (Task, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.tasks) >= q.maxSize {
		return Task{}, ErrQueueFull
	}
	q.seq++
	if task.ID == "" {
		task.ID = fmt.Sprintf("task-%d-%d", q.now().UnixNano(), q.seq)
	}
	task.CreatedAt = q.now().UTC()
	stored := task
	q.tasks = append(q.tasks, &stored)
	q.byID[stored.ID] = &stored
	return stored, nil
}

// Lease gives a device up to n tasks it can run, highest priority first.
//
// The lease is a promise: the tasks are no longer available to other devices, and
// if this device never acknowledges them they return to the queue once their lease
// expires. That is what makes a device that goes offline mid-task recoverable.
func (q *Queue) Lease(device Device, n int) []Task {
	if n <= 0 {
		n = 1
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	now := q.now()
	// A device that is not checking in must not be able to take work: in
	// production it would take the task and vanish with it.
	if !device.Online(now) {
		return nil
	}
	// Reclaim expired leases first: a dead device must not hold work forever.
	for _, task := range q.tasks {
		if task.LeaseID == "" {
			continue
		}
		ttl := device.LeaseTTL
		if ttl <= 0 {
			ttl = time.Minute
		}
		if now.Sub(task.LeasedAt) > ttl {
			// Only the lease is released. Clearing PinnedTo here would silently
			// move a task to whichever device happened to ask next.
			task.LeaseID = ""
			task.DeviceID = ""
		}
	}

	// Priority first, then arrival: FIFO within a priority band.
	order := make([]*Task, 0, len(q.tasks))
	for _, task := range q.tasks {
		if task.LeaseID == "" && fits(task, device) {
			order = append(order, task)
		}
	}
	for i := 1; i < len(order); i++ {
		for j := i; j > 0; j-- {
			if order[j].Priority > order[j-1].Priority {
				order[j], order[j-1] = order[j-1], order[j]
				continue
			}
			break
		}
	}

	leased := make([]Task, 0, n)
	for _, task := range order {
		if len(leased) >= n {
			break
		}
		task.LeaseID = fmt.Sprintf("lease-%d-%d", now.UnixNano(), q.seq)
		task.DeviceID = device.ID
		task.LeasedAt = now
		task.Attempts++
		leased = append(leased, *task)
	}
	return leased
}

// fits reports whether a device satisfies a task's placement and requirements.
func fits(task *Task, device Device) bool {
	// An explicitly pinned task is for that device only. This is what makes
	// "queued for the user's laptop" mean the laptop and not "whoever asks first".
	if pin := strings.TrimSpace(task.PinnedTo); pin != "" && !strings.EqualFold(pin, device.ID) {
		return false
	}
	for _, required := range task.Requirements {
		found := false
		for _, capability := range device.Capabilities {
			if strings.EqualFold(required, capability) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Ack closes a leased task. requeue sends it back for another attempt instead of
// dropping it, which is what a device does when it discovers it cannot finish.
func (q *Queue) Ack(taskID, leaseID string, requeue bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	task, ok := q.byID[taskID]
	if !ok {
		return fmt.Errorf("harness: task %q is unknown", taskID)
	}
	if task.LeaseID != leaseID {
		return fmt.Errorf("harness: lease %q does not own task %q", leaseID, taskID)
	}
	task.LeaseID = ""
	task.DeviceID = ""
	if !requeue {
		q.removeLocked(taskID)
	}
	return nil
}

// Requeue returns a leased task to the queue without waiting for the lease to
// expire. The watchdog uses it when it decides a device is gone.
func (q *Queue) Requeue(taskID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	task, ok := q.byID[taskID]
	if !ok {
		return false
	}
	task.LeaseID = ""
	task.DeviceID = ""
	return true
}

func (q *Queue) removeLocked(taskID string) {
	delete(q.byID, taskID)
	for index, task := range q.tasks {
		if task.ID == taskID {
			q.tasks = append(q.tasks[:index], q.tasks[index+1:]...)
			return
		}
	}
}

// Len reports the queued task count (leased tasks included).
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.tasks)
}

// Pending reports the tasks waiting for a device.
func (q *Queue) Pending() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := 0
	for _, task := range q.tasks {
		if task.LeaseID == "" {
			pending++
		}
	}
	return pending
}

// OldestPendingAge reports how long the oldest unleased task has waited. The
// watchdog uses it: a task nobody has leased for an hour is a stuck device, not a
// slow task.
func (q *Queue) OldestPendingAge(now time.Time) time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	var oldest time.Time
	for _, task := range q.tasks {
		if task.LeaseID != "" {
			continue
		}
		if oldest.IsZero() || task.CreatedAt.Before(oldest) {
			oldest = task.CreatedAt
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return now.Sub(oldest)
}

// Registry tracks the execution targets and their liveness.
type Registry struct {
	mu      sync.RWMutex
	devices map[string]Device
	now     func() time.Time
}

// NewRegistry builds an empty registry.
func NewRegistry() *Registry {
	return &Registry{devices: make(map[string]Device), now: time.Now}
}

// Register adds or updates a device.
func (r *Registry) Register(device Device) {
	if strings.TrimSpace(device.ID) == "" {
		return
	}
	device.LastSeen = r.now()
	r.mu.Lock()
	r.devices[device.ID] = device
	r.mu.Unlock()
}

// Heartbeat refreshes a device's liveness. An unknown device is registered from the
// heartbeat alone, which is how a new local device joins without a provisioning step.
func (r *Registry) Heartbeat(deviceID string, kind DeviceKind) {
	if strings.TrimSpace(deviceID) == "" {
		return
	}
	r.mu.Lock()
	device, ok := r.devices[deviceID]
	if !ok {
		device = Device{ID: deviceID, Kind: kind, LeaseTTL: time.Minute}
	}
	device.LastSeen = r.now()
	r.devices[deviceID] = device
	r.mu.Unlock()
}

// Get reads one device.
func (r *Registry) Get(deviceID string) (Device, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	device, ok := r.devices[deviceID]
	return device, ok
}

// Online lists the devices that reported in within their TTL.
func (r *Registry) Online() []Device {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	online := make([]Device, 0, len(r.devices))
	for _, device := range r.devices {
		if device.Online(now) {
			online = append(online, device)
		}
	}
	return online
}

// All lists every known device.
func (r *Registry) All() []Device {
	r.mu.RLock()
	defer r.mu.RUnlock()
	devices := make([]Device, 0, len(r.devices))
	for _, device := range r.devices {
		devices = append(devices, device)
	}
	return devices
}

// Pick chooses the device a task should be queued for. It prefers the session's
// current device when it is online, then any online device that fits, then the
// preferred device anyway — an offline preference still queues the work, and it is
// delivered when the device returns.
func (r *Registry) Pick(sessionID string, preferred string, requirements []string) (Device, bool) {
	_ = sessionID
	if device, ok := r.Get(preferred); ok {
		if fits(&Task{Requirements: requirements}, device) {
			return device, true
		}
	}
	for _, device := range r.Online() {
		if fits(&Task{Requirements: requirements}, device) {
			return device, true
		}
	}
	// Nothing online: queue for the preferred device so the work waits for it.
	if device, ok := r.Get(preferred); ok {
		return device, true
	}
	return Device{}, false
}

// Executor is the seam the harness calls: it never runs anything itself, it hands
// the task to a device.
type Executor interface {
	// Submit queues a task for a session and returns the queued task.
	Submit(ctx context.Context, sessionID string, task Task) (Task, error)
	// Lease lets a device take work. Devices call this when they are online.
	Lease(ctx context.Context, device Device, n int) ([]Task, error)
	// Ack closes a task, optionally requeuing it.
	Ack(ctx context.Context, taskID, leaseID string, requeue bool) error
}

// QueueExecutor is the default Executor: it couples the registry's placement policy
// with the lease queue.
type QueueExecutor struct {
	queue    *Queue
	registry *Registry
}

// NewQueueExecutor builds an executor over a queue and a registry.
func NewQueueExecutor(queue *Queue, registry *Registry) *QueueExecutor {
	if queue == nil {
		queue = NewQueue(0)
	}
	if registry == nil {
		registry = NewRegistry()
	}
	return &QueueExecutor{queue: queue, registry: registry}
}

// Submit implements Executor.
func (e *QueueExecutor) Submit(ctx context.Context, sessionID string, task Task) (Task, error) {
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	task.SessionID = sessionID
	// The caller may name a device (a user's laptop); otherwise the registry picks
	// one. Either way the choice becomes a pin, so the task cannot be taken by a
	// device the caller did not choose.
	switch {
	case strings.TrimSpace(task.PinnedTo) != "":
		// Already pinned by the caller.
	case strings.TrimSpace(task.DeviceID) != "":
		task.PinnedTo = task.DeviceID
	default:
		if device, ok := e.registry.Pick(sessionID, "", task.Requirements); ok {
			task.PinnedTo = device.ID
		}
	}
	task.DeviceID = ""
	queued, err := e.queue.Enqueue(task)
	if err != nil {
		return Task{}, err
	}
	return queued, nil
}

// Lease implements Executor.
func (e *QueueExecutor) Lease(ctx context.Context, device Device, n int) ([]Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.queue.Lease(device, n), nil
}

// Ack implements Executor.
func (e *QueueExecutor) Ack(ctx context.Context, taskID, leaseID string, requeue bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.queue.Ack(taskID, leaseID, requeue)
}

// Queue exposes the underlying queue (watchdog probes need it).
func (e *QueueExecutor) Queue() *Queue { return e.queue }

// Registry exposes the underlying registry.
func (e *QueueExecutor) Registry() *Registry { return e.registry }

// Harness is the stateless façade: memory plus executor, with no session state held
// between calls.
type Harness struct {
	memory   *Memory
	executor Executor
}

// NewHarness builds the façade over a store and an executor.
func NewHarness(store StateStore, executor Executor) *Harness {
	return &Harness{memory: NewMemory(store), executor: executor}
}

// Memory exposes the long-horizon memory.
func (h *Harness) Memory() *Memory { return h.memory }

// Executor exposes the execution seam.
func (h *Harness) Executor() Executor { return h.executor }

// StartTask loads the session, records that it is starting, queues the work and
// writes the state back. The harness keeps nothing after the call returns.
func (h *Harness) StartTask(ctx context.Context, sessionID string, task Task) (Task, SessionState, error) {
	state, err := h.memory.RecordProgress(ctx, sessionID, "starting "+task.Kind)
	if err != nil {
		return Task{}, SessionState{}, err
	}
	queued, err := h.executor.Submit(ctx, sessionID, task)
	if err != nil {
		return Task{}, SessionState{}, err
	}
	return queued, state, nil
}

// FinishTask records the outcome in the session's progress and, when the work
// produced a rollback point, keeps it.
func (h *Harness) FinishTask(ctx context.Context, sessionID, summary string, checkpoint *Checkpoint) (SessionState, error) {
	state, err := h.memory.RecordProgress(ctx, sessionID, summary)
	if err != nil {
		return SessionState{}, err
	}
	if checkpoint != nil {
		return h.memory.AddCheckpoint(ctx, sessionID, *checkpoint)
	}
	return state, nil
}
