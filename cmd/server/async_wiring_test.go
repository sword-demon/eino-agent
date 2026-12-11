package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	einoTool "github.com/cloudwego/eino/components/tool"

	"eino-agent/internal/async"
	"eino-agent/internal/router"
	"eino-agent/internal/worker"
)

func asyncTestLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// recordingDispatcher is a router.Dispatcher that only records what it was
// asked to run; these tests never need a real decision or execution.
type recordingDispatcher struct {
	mu      sync.Mutex
	tasks   []router.Task
	stopped bool
}

func (d *recordingDispatcher) Dispatch(_ context.Context, task router.Task) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if task.ID == "" {
		task.ID = fmt.Sprintf("router-task-%d", len(d.tasks)+1)
	}
	d.tasks = append(d.tasks, task)
	return task.ID, nil
}

func (d *recordingDispatcher) Close() { d.stopped = true }

func (d *recordingDispatcher) recorded() []router.Task {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]router.Task(nil), d.tasks...)
}

// invokeTool runs one tool and decodes its JSON answer.
func invokeTool[T any](t *testing.T, tool einoTool.InvokableTool, args string) T {
	t.Helper()
	out, err := tool.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatalf("InvokableRun: %v", err)
	}
	var decoded T
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return decoded
}

// asyncStartAnswer mirrors the async_start success shape.
type asyncStartAnswer struct {
	JobID  string `json:"job_id"`
	Status string `json:"status"`
	Note   string `json:"note"`
	Code   int    `json:"code"`
	Error  string `json:"error"`
}

// startToolByName finds async_start among the tools the wiring hands to workers.
func startToolByName(t *testing.T, tools []einoTool.BaseTool) einoTool.InvokableTool {
	t.Helper()
	for _, base := range tools {
		info, err := base.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if info.Name != async.StartToolName {
			continue
		}
		invokable, ok := base.(einoTool.InvokableTool)
		if !ok {
			t.Fatalf("%s is not invokable", info.Name)
		}
		return invokable
	}
	t.Fatalf("no %s tool in the worker toolset", async.StartToolName)
	return nil
}

// wiredPool builds a pool whose Sink mirrors the production wiring: the result
// goes to the ledger, and only launcher-owned tasks produce a callback.
func wiredPool(t *testing.T, stack *asyncStack, runner worker.Runner) *worker.Pool {
	t.Helper()
	pool := worker.New(worker.PoolOptions{
		Runners: worker.Registry{
			"repro":  runner,
			"review": runner,
		},
		Sink:   func(result worker.Result) { stack.complete(result) },
		Logger: asyncTestLogger(),
	})
	t.Cleanup(pool.Close)
	return pool
}

func TestWorkerToolsetContainsAsyncTools(t *testing.T) {
	stack := newAsyncStack(asyncTestLogger())
	tools, err := stack.tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	names := make([]string, 0, len(tools))
	for _, base := range tools {
		info, err := base.Info(context.Background())
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		names = append(names, info.Name)
	}
	if !contains(names, async.StartToolName) || !contains(names, async.StopToolName) {
		t.Fatalf("tool names = %v, want %s and %s", names, async.StartToolName, async.StopToolName)
	}
}

func TestAsyncStackStartReturnsRunningWhilePoolWorks(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	runner := worker.RunnerFunc(func(ctx context.Context, task worker.Task) (string, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})

	stack := newAsyncStack(asyncTestLogger())
	tools, err := stack.tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	pool := wiredPool(t, stack, runner)
	t.Cleanup(func() { close(release) })
	stack.bind(pool, nil)

	start := startToolByName(t, tools)
	started := time.Now()
	answer := invokeTool[asyncStartAnswer](t, start,
		`{"operation":"repro","instruction":"reproduce the panic","session_id":"session-1"}`)
	elapsed := time.Since(started)

	if answer.Code != 0 {
		t.Fatalf("code = %d (%s), want success", answer.Code, answer.Error)
	}
	if answer.JobID == "" {
		t.Fatal("job_id is empty")
	}
	// "Immediately" means the answer arrived while the runner was still
	// blocked: the elapsed bound and the status check below prove both halves.
	if elapsed > 100*time.Millisecond {
		t.Fatalf("async_start took %v, want an immediate return", elapsed)
	}
	if answer.Status != string(async.StatusRunning) {
		t.Fatalf("status = %q, want running", answer.Status)
	}
	if answer.Note == "" {
		t.Fatal("note is empty: the model needs the do-not-wait reminder")
	}

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("the job never reached the pool")
	}
	job, ok := stack.Job(answer.JobID)
	if !ok || job.Status != async.StatusRunning {
		t.Fatalf("job = %+v (known=%v), want running while the task is still blocked", job, ok)
	}
	if job.SessionID != "session-1" || job.Operation != "repro" {
		t.Fatalf("job = %+v, want the request's session and operation", job)
	}
	if !stack.launcher.ownsJob(answer.JobID) {
		t.Fatal("the launcher does not own the job it started")
	}
}

func TestAsyncStackCompletionBecomesRouterEvent(t *testing.T) {
	stack := newAsyncStack(asyncTestLogger())
	tools, err := stack.tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	pool := wiredPool(t, stack, worker.RunnerFunc(func(ctx context.Context, task worker.Task) (string, error) {
		return "no issues found", nil
	}))
	dispatcher := &recordingDispatcher{}
	notifier := &recordingNotifier{}
	rt := router.New(router.RouterOptions{
		Context:    router.NewSharedContext(),
		Dispatcher: dispatcher,
		Notifier:   notifier,
		Logger:     asyncTestLogger(),
	})
	stack.bind(pool, rt)

	start := startToolByName(t, tools)
	answer := invokeTool[asyncStartAnswer](t, start,
		`{"operation":"review","instruction":"review the patch","channel":"im","session_id":"session-9"}`)
	if answer.Code != 0 {
		t.Fatalf("code = %d (%s), want success", answer.Code, answer.Error)
	}

	// Wait for the router side. The shared context is written before the
	// callback is delivered, so the notification is the later observable step.
	waitFor(t, 2*time.Second, func() bool {
		channel, _ := notifier.last()
		return channel != ""
	})

	job, ok := stack.Job(answer.JobID)
	if !ok {
		t.Fatal("the job disappeared from the ledger")
	}
	if job.Status != async.StatusDone {
		t.Fatalf("job status = %q, want done", job.Status)
	}
	if job.Output != "no issues found" {
		t.Fatalf("job output = %q", job.Output)
	}

	if stack.launcher.ownsJob(answer.JobID) {
		t.Fatal("the ownership claim was not released after the completion")
	}
	snapshot := rt.Context().Snapshot()
	if !strings.Contains(snapshot, "async job finished: done") {
		t.Fatalf("the callback event is missing its subject:\n%s", snapshot)
	}
	// The router treats a callback as the answer to accepted work: it delivers
	// it to the origin channel instead of dispatching another task. Dispatching
	// would start a job whose completion is another callback, forever.
	if got := len(dispatcher.recorded()); got != 0 {
		t.Fatalf("the router dispatched %d tasks for the callback, want 0", got)
	}
	channel, text := notifier.last()
	if channel != "im" {
		t.Fatalf("notified channel = %q, want the job's origin channel", channel)
	}
	if !strings.Contains(text, "no issues found") {
		t.Fatalf("notification text = %q, want the job output", text)
	}
}

func TestAsyncSinkIgnoresRouterDispatchedTasks(t *testing.T) {
	completions := make(chan async.Completion, 4)
	stack := newAsyncStack(asyncTestLogger())
	stack.service = async.New(stack.launcher, async.Options{
		Logger:     asyncTestLogger(),
		OnComplete: func(c async.Completion) { completions <- c },
	})

	// A task the router dispatched itself is not an async job: feeding it back
	// as a callback event would start another task, and another, forever.
	stack.complete(worker.Result{TaskID: "router-task-1", Kind: router.KindRepro, Status: worker.StatusOK})

	select {
	case c := <-completions:
		t.Fatalf("router task produced a callback: %+v", c)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPoolLauncherReportsUnknownOperation(t *testing.T) {
	stack := newAsyncStack(asyncTestLogger())
	tools, err := stack.tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	pool := wiredPool(t, stack, worker.RunnerFunc(func(ctx context.Context, task worker.Task) (string, error) {
		return "ok", nil
	}))
	stack.bind(pool, nil)

	start := startToolByName(t, tools)
	answer := invokeTool[asyncStartAnswer](t, start, `{"operation":"unknown-kind","instruction":"x"}`)
	if answer.Code != 400 {
		t.Fatalf("code = %d (%s), want 400 for an unknown operation", answer.Code, answer.Error)
	}
	if answer.JobID != "" {
		t.Fatalf("job_id = %q, want empty", answer.JobID)
	}
}

func TestAsyncStackStopCancelsPoolTask(t *testing.T) {
	entered := make(chan struct{}, 1)
	stack := newAsyncStack(asyncTestLogger())
	tools, err := stack.tools()
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	pool := wiredPool(t, stack, worker.RunnerFunc(func(ctx context.Context, task worker.Task) (string, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}))
	stack.bind(pool, nil)

	start := startToolByName(t, tools)
	answer := invokeTool[asyncStartAnswer](t, start, `{"operation":"repro","instruction":"x"}`)
	if answer.Code != 0 {
		t.Fatalf("start code = %d (%s)", answer.Code, answer.Error)
	}
	<-entered

	stop, err := async.NewStopTool(stack.service)
	if err != nil {
		t.Fatalf("NewStopTool: %v", err)
	}
	stopAnswer := invokeTool[struct {
		JobID   string `json:"job_id"`
		Stopped bool   `json:"stopped"`
		Code    int    `json:"code"`
	}](t, stop, `{"job_id":"`+answer.JobID+`"}`)
	if !stopAnswer.Stopped {
		t.Fatalf("stopped = false (code %d)", stopAnswer.Code)
	}

	// The cancellation travels: pool task ctx ends, the Sink reports canceled,
	// and the ledger records it.
	waitFor(t, 2*time.Second, func() bool {
		job, ok := stack.Job(answer.JobID)
		return ok && job.Status == async.StatusCanceled
	})
}

// waitFor polls condition until it holds or the deadline passes.
func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met before the deadline")
}

// contains reports whether values holds want.
func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// recordingNotifier records what the router delivered back to a channel.
type recordingNotifier struct {
	mu       sync.Mutex
	channels []string
	texts    []string
}

func (n *recordingNotifier) Notify(_ context.Context, channel string, text string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.channels = append(n.channels, channel)
	n.texts = append(n.texts, text)
	return nil
}

func (n *recordingNotifier) last() (string, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.channels) == 0 {
		return "", ""
	}
	return n.channels[len(n.channels)-1], n.texts[len(n.texts)-1]
}

// fakeSessionSink records what would have been appended to a conversation.
type fakeSessionSink struct {
	mu      sync.Mutex
	session []string
	texts   []string
}

func (f *fakeSessionSink) AppendNotice(_ context.Context, sessionID, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.session = append(f.session, sessionID)
	f.texts = append(f.texts, content)
	return nil
}

// stubLauncher starts jobs instantly and reports the id the caller must use.
type stubLauncher struct{ seq atomic.Int64 }

func (l *stubLauncher) Start(context.Context, async.StartRequest) (string, error) {
	return fmt.Sprintf("job-%d", l.seq.Add(1)), nil
}

func (l *stubLauncher) Cancel(string) bool { return true }

// TestAsyncCompletionLandsInSession: the finished job must become history in the
// conversation that started it, otherwise the interactive agent can never read
// the result and the "keep talking while it runs" promise is empty.
func TestAsyncCompletionLandsInSession(t *testing.T) {
	stack := newAsyncStack(routerTestLogger())
	stack.service = async.New(&stubLauncher{}, async.Options{OnComplete: stack.onJobComplete})
	stack.router = router.New(router.RouterOptions{})

	sink := &fakeSessionSink{}
	stack.bindSession(sink)

	job, err := stack.service.Start(context.Background(), async.StartRequest{
		Operation: "repro",
		SessionID: "session-42",
		Channel:   "im",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stack.service.Complete(async.Completion{
		JobID:     job.ID,
		Operation: "repro",
		Status:    async.StatusFailed,
		Output:    "部分产出：已扫描 3 个文件",
		Error:     "模型端点返回 401",
	})

	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.session) != 1 || sink.session[0] != "session-42" {
		t.Fatalf("appended to %v, want [session-42]", sink.session)
	}
	if !strings.Contains(sink.texts[0], "401") {
		t.Fatalf("session notice lost the failure reason: %q", sink.texts[0])
	}
	if strings.Contains(sink.texts[0], "部分产出") {
		t.Fatalf("session notice presented partial output as the reason: %q", sink.texts[0])
	}
}
