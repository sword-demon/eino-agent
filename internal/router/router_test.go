package router

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDispatcher records dispatched tasks and models a task that starts running
// and has not finished when Dispatch returns.
type fakeDispatcher struct {
	mu         sync.Mutex
	tasks      []Task
	inflight   atomic.Int32
	dispatchER error
	closed     atomic.Bool
}

func (d *fakeDispatcher) Dispatch(_ context.Context, task Task) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dispatchER != nil {
		return "", d.dispatchER
	}
	// A dispatcher must honour the id the router assigned; only an id-less task
	// gets one from the dispatcher. The real pool behaves this way.
	if task.ID == "" {
		task.ID = fmt.Sprintf("task-%d", len(d.tasks)+1)
	}
	id := task.ID
	d.tasks = append(d.tasks, task)
	// The task has started and is still running: a router that waited for
	// execution would never return from Handle.
	d.inflight.Add(1)
	return id, nil
}

func (d *fakeDispatcher) Close() { d.closed.Store(true) }

func (d *fakeDispatcher) recorded() []Task {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Task(nil), d.tasks...)
}

func TestRouterHasNoExecutionTools(t *testing.T) {
	if err := ValidateRouterTools(ExecutionToolDenylist); err == nil {
		t.Fatal("ValidateRouterTools accepted the execution denylist")
	}
	if err := ValidateRouterTools(RouterToolSpec()); err != nil {
		t.Fatalf("ValidateRouterTools rejected the router spec: %v", err)
	}
	// An unknown name is a violation too: the allowlist is closed, so a tool
	// added upstream cannot reach the router without an explicit decision.
	if err := ValidateRouterTools([]string{"some_new_tool"}); !errors.Is(err, ErrRouterToolViolation) {
		t.Fatalf("unknown tool error = %v, want ErrRouterToolViolation", err)
	}
	// A mixed set must fail on the first execution tool it sees.
	if err := ValidateRouterTools([]string{"dispatch_task", "terminal_exec"}); !errors.Is(err, ErrRouterToolViolation) {
		t.Fatalf("mixed toolset error = %v, want ErrRouterToolViolation", err)
	}
}

func TestRouterHandleDedupes(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	router := New(RouterOptions{Dispatcher: dispatcher})

	event := ChannelEvent{
		ID:      "evt-dup",
		Channel: "im",
		Actor:   "alice",
		Subject: "bug",
		Body:    "something failed",
	}
	first, err := router.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("first Handle: %v", err)
	}
	if first.Duplicate {
		t.Fatal("first Handle reported a duplicate")
	}
	if len(first.TaskIDs) == 0 {
		t.Fatal("first Handle dispatched no task")
	}

	second, err := router.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("second Handle: %v", err)
	}
	if !second.Duplicate {
		t.Fatal("second Handle did not report a duplicate")
	}
	if len(second.TaskIDs) != 0 {
		t.Fatalf("duplicate dispatched %v, want none", second.TaskIDs)
	}
	if got := len(dispatcher.recorded()); got != 1 {
		t.Fatalf("dispatcher saw %d tasks, want 1", got)
	}
	// Only the first delivery belongs in the shared context.
	if got := strings.Count(router.Context().Snapshot(), "evt-dup"); got != 1 {
		t.Fatalf("event appears %d times in the snapshot, want 1", got)
	}
}

func TestRouterHandleDispatchesAndReturnsImmediately(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	router := New(RouterOptions{Dispatcher: dispatcher})

	event := ChannelEvent{
		ID:      "evt-fast",
		Channel: "github",
		Actor:   "octocat",
		Subject: "PR #7",
		Body:    "please review this change",
	}

	start := time.Now()
	handled, err := router.Handle(context.Background(), event)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("Handle took %v, want an immediate return", elapsed)
	}
	if len(handled.TaskIDs) == 0 {
		t.Fatal("Handle returned no task ids")
	}
	// The dispatched work is still running: Handle did not wait for it.
	if got := dispatcher.inflight.Load(); got == 0 {
		t.Fatal("Handle waited for task completion")
	}

	tasks := dispatcher.recorded()
	if len(tasks) != 1 {
		t.Fatalf("dispatched %d tasks, want 1", len(tasks))
	}
	if tasks[0].Channel != "github" || tasks[0].EventID != "evt-fast" {
		t.Fatalf("task channel/event = %q/%q, want github/evt-fast", tasks[0].Channel, tasks[0].EventID)
	}
	if tasks[0].Kind != KindReview {
		t.Fatalf("kind = %q, want %q for a review request", tasks[0].Kind, KindReview)
	}
	if tasks[0].Instruction == "" {
		t.Fatal("task instruction is empty")
	}
}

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

func TestRouterOnTaskResultUpdatesSharedContext(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	notifier := &recordingNotifier{}
	router := New(RouterOptions{Dispatcher: dispatcher, Notifier: notifier})

	handled, err := router.Handle(context.Background(), ChannelEvent{
		ID:      "evt-result",
		Channel: "im",
		Actor:   "alice",
		Subject: "repro this failure",
		Body:    "steps to reproduce",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(handled.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want 1", handled.TaskIDs)
	}
	taskID := handled.TaskIDs[0]
	if snapshot := router.Context().Snapshot(); !contains(snapshot, "in flight: 1") {
		t.Fatalf("snapshot before result does not show the task in flight:\n%s", snapshot)
	}

	router.OnTaskResult(Result{
		TaskID:   taskID,
		Kind:     KindRepro,
		Status:   StatusOK,
		Output:   "reproduced on main",
		Attempts: 1,
		Duration: 120 * time.Millisecond,
	})

	snapshot := router.Context().Snapshot()
	if !contains(snapshot, "in flight: 0") {
		t.Fatalf("snapshot after result still shows work in flight:\n%s", snapshot)
	}
	if !contains(snapshot, taskID) || !contains(snapshot, "reproduced on main") {
		t.Fatalf("snapshot does not contain the result:\n%s", snapshot)
	}

	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.channels) != 1 || notifier.channels[0] != "im" {
		t.Fatalf("notified channels = %v, want [im]", notifier.channels)
	}
	if !contains(notifier.texts[0], "reproduced on main") {
		t.Fatalf("notification text = %q", notifier.texts[0])
	}
}

func TestRouterHandleSurfacesDispatchFailure(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchER: errors.New("queue full")}
	router := New(RouterOptions{Dispatcher: dispatcher})

	_, err := router.Handle(context.Background(), ChannelEvent{ID: "evt-fail", Channel: "im", Body: "bug"})
	if err == nil {
		t.Fatal("Handle swallowed a dispatch failure")
	}
}

func TestRouterWithoutDispatcherStillRecordsEvent(t *testing.T) {
	router := New(RouterOptions{})
	handled, err := router.Handle(context.Background(), ChannelEvent{ID: "evt-nodispatch", Channel: "im", Body: "bug"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(handled.TaskIDs) != 0 {
		t.Fatalf("task ids = %v, want none without a dispatcher", handled.TaskIDs)
	}
	if got := strings.Count(router.Context().Snapshot(), "evt-nodispatch"); got != 1 {
		t.Fatalf("event appears %d times in the snapshot, want 1", got)
	}
}

func TestRuleRouterAgentMapsChannelsAndKeywords(t *testing.T) {
	cases := []struct {
		name     string
		event    ChannelEvent
		wantKind string
	}{
		{name: "github defaults to review", event: ChannelEvent{Channel: "github", Subject: "PR #1"}, wantKind: KindReview},
		{name: "failure keyword wins", event: ChannelEvent{Channel: "im", Subject: "login panic"}, wantKind: KindRepro},
		{name: "review keyword", event: ChannelEvent{Channel: "email", Body: "please review the patch"}, wantKind: KindReview},
		{name: "im default is repro", event: ChannelEvent{Channel: "im", Body: "hello"}, wantKind: KindRepro},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tasks, err := RuleRouterAgent{}.Decide(context.Background(), "", tc.event)
			if err != nil {
				t.Fatalf("Decide: %v", err)
			}
			if len(tasks) != 1 {
				t.Fatalf("tasks = %d, want 1", len(tasks))
			}
			if tasks[0].Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", tasks[0].Kind, tc.wantKind)
			}
		})
	}
}

func TestSharedContextTrimsEventsToLimit(t *testing.T) {
	shared := NewSharedContextWithLimit(3)
	for i := 0; i < 10; i++ {
		shared.RecordEvent(ChannelEvent{ID: fmt.Sprintf("evt-%d", i), Channel: "im"})
	}
	snapshot := shared.Snapshot()
	if contains(snapshot, "evt-0") {
		t.Fatal("the oldest event was not dropped")
	}
	if !contains(snapshot, "evt-9") {
		t.Fatal("the newest event is missing")
	}
}

// contains is a tiny strings.Contains helper keeping the assertions readable.
func contains(haystack, needle string) bool {
	return strings.Contains(haystack, needle)
}

// TestRouterHandleReleasesDedupeWhenDispatchFails guards the retry path: a
// delivery accepted by the router but not queued must stay retryable. Without
// releasing the dedupe entry, the provider's retry of the same event id would
// be answered as a duplicate and the task would be lost for good.
func TestRouterHandleReleasesDedupeWhenDispatchFails(t *testing.T) {
	dispatcher := &fakeDispatcher{dispatchER: errors.New("queue full")}
	rt := New(RouterOptions{Dispatcher: dispatcher})
	event := ChannelEvent{ID: "retry-me", Channel: "im", Body: "boom"}

	if _, err := rt.Handle(context.Background(), event); err == nil {
		t.Fatal("first Handle succeeded, want the dispatch error")
	}

	// The provider retries the same delivery; it must be dispatched, not
	// silently dropped as a duplicate.
	dispatcher.mu.Lock()
	dispatcher.dispatchER = nil
	dispatcher.mu.Unlock()

	handled, err := rt.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("retry Handle: %v", err)
	}
	if handled.Duplicate {
		t.Fatal("retry was treated as a duplicate; the task is lost")
	}
	if len(handled.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want one dispatched task", handled.TaskIDs)
	}
}

// TestSharedContextForgetIsNarrow: forgetting an id that was never seen must not
// make a later delivery look new twice over.
func TestSharedContextForgetIsNarrow(t *testing.T) {
	shared := NewSharedContext()
	if shared.IsDuplicate("evt") {
		t.Fatal("first sighting reported as duplicate")
	}
	shared.Forget("evt")
	if shared.IsDuplicate("evt") {
		t.Fatal("forgotten event was still treated as duplicate")
	}
	if !shared.IsDuplicate("evt") {
		t.Fatal("after re-registering, the event is not tracked again")
	}
}

// TestRouterHandleRecordsTaskBeforeDispatch guards the in-flight bookkeeping
// order: a runner that finishes inside Dispatch must not be resurrected as a
// permanently active task. The fake dispatcher reports the result before it
// returns, which is exactly what a runner failing on a bad credential does.
func TestRouterHandleRecordsTaskBeforeDispatch(t *testing.T) {
	shared := NewSharedContext()
	var rt *Router
	dispatcher := dispatchFunc(func(_ context.Context, task Task) (string, error) {
		// The task completes before Dispatch returns.
		rt.OnTaskResult(Result{TaskID: task.ID, Kind: task.Kind, Status: StatusOK, Output: "done"})
		return task.ID, nil
	})
	rt = New(RouterOptions{Dispatcher: dispatcher, Context: shared})

	handled, err := rt.Handle(context.Background(), ChannelEvent{ID: "fast", Channel: "im", Body: "go"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(handled.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want one", handled.TaskIDs)
	}
	snapshot := shared.Snapshot()
	if contains(snapshot, "in flight: 0") != true {
		t.Fatalf("snapshot still shows a task in flight after it completed:\n%s", snapshot)
	}
	if !contains(snapshot, "status=ok") {
		t.Fatalf("snapshot is missing the completed result:\n%s", snapshot)
	}
}

// TestRouterHandleForgetsEventWhenDecisionFails: a decision error must leave the
// delivery retryable, otherwise the provider's retry is answered as a duplicate
// and the event is lost.
func TestRouterHandleForgetsEventWhenDecisionFails(t *testing.T) {
	shared := NewSharedContext()
	agent := &flakyAgent{failures: 1}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{Context: shared, Agent: agent, Dispatcher: dispatcher})

	event := ChannelEvent{ID: "decide-retry", Channel: "im", Body: "boom"}
	if _, err := rt.Handle(context.Background(), event); err == nil {
		t.Fatal("first Handle succeeded, want the decision error")
	}
	handled, err := rt.Handle(context.Background(), event)
	if err != nil {
		t.Fatalf("retry Handle: %v", err)
	}
	if handled.Duplicate {
		t.Fatal("retry was treated as a duplicate after a failed decision")
	}
	if len(handled.TaskIDs) != 1 {
		t.Fatalf("task ids = %v, want one dispatched task", handled.TaskIDs)
	}
}

// TestRouterHandleRejectsDecisionWithoutKind: a decision that yields nothing
// dispatchable is an error, not a silent 200 with no work.
func TestRouterHandleRejectsDecisionWithoutKind(t *testing.T) {
	rt := New(RouterOptions{Dispatcher: &fakeDispatcher{}, Agent: emptyKindAgent{}})
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "no-kind", Channel: "im"}); err == nil {
		t.Fatal("Handle accepted a decision with no dispatchable task")
	}
	// The delivery stayed retryable.
	if rt.shared.IsDuplicate("no-kind") {
		t.Fatal("event stayed deduplicated after producing no work")
	}
}

// TestRouterAbandonsTaskWhenDispatcherRewritesID: correlation depends on the
// dispatcher keeping the router's id; a rewrite must fail loudly and leave no
// phantom in-flight entry.
func TestRouterAbandonsTaskWhenDispatcherRewritesID(t *testing.T) {
	shared := NewSharedContext()
	rt := New(RouterOptions{Context: shared, Dispatcher: dispatchFunc(
		func(context.Context, Task) (string, error) { return "someone-elses-id", nil },
	)})
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "rewrite", Channel: "im"}); err == nil {
		t.Fatal("Handle accepted a dispatcher that rewrote the task id")
	}
	if snapshot := shared.Snapshot(); !contains(snapshot, "in flight: 0") {
		t.Fatalf("phantom in-flight task left behind:\n%s", snapshot)
	}
}

// dispatchFunc adapts a function to Dispatcher.
type dispatchFunc func(context.Context, Task) (string, error)

func (f dispatchFunc) Dispatch(ctx context.Context, task Task) (string, error) { return f(ctx, task) }
func (f dispatchFunc) Close()                                                  {}

// flakyAgent fails its first N decisions, then succeeds.
type flakyAgent struct{ failures int }

func (a *flakyAgent) Decide(context.Context, string, ChannelEvent) ([]Task, error) {
	if a.failures > 0 {
		a.failures--
		return nil, errors.New("decision model unavailable")
	}
	return []Task{{Kind: KindRepro}}, nil
}

// emptyKindAgent returns a task the router cannot dispatch.
type emptyKindAgent struct{}

func (emptyKindAgent) Decide(context.Context, string, ChannelEvent) ([]Task, error) {
	return []Task{{Instruction: "no kind"}}, nil
}

// TestRouterDiscardsDecisionSuppliedID: the router owns the task id. A decision
// that invents one would make two events collide in the shared context, losing
// the second result's channel attribution.
func TestRouterDiscardsDecisionSuppliedID(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{Dispatcher: dispatcher, Agent: fixedIDAgent{}})

	first, err := rt.Handle(context.Background(), ChannelEvent{ID: "e1", Channel: "im", Body: "first report"})
	if err != nil {
		t.Fatalf("Handle first: %v", err)
	}
	second, err := rt.Handle(context.Background(), ChannelEvent{ID: "e2", Channel: "im", Body: "second report"})
	if err != nil {
		t.Fatalf("Handle second: %v", err)
	}
	if first.TaskIDs[0] == second.TaskIDs[0] {
		t.Fatalf("both events share task id %q", first.TaskIDs[0])
	}
	if snapshot := rt.Context().Snapshot(); !contains(snapshot, "in flight: 2") {
		t.Fatalf("tasks did not both stay in flight:\n%s", snapshot)
	}
}

// TestRouterRefusesExecutionToolsOnItsAgent: the allowlist is load-bearing. A
// router configured with an execution tool must lose its model and fall back to
// rules rather than gain a shell.
func TestRouterRefusesExecutionToolsOnItsAgent(t *testing.T) {
	agent := &recordingAgent{}
	rt := New(RouterOptions{
		Dispatcher:  &fakeDispatcher{},
		Agent:       agent,
		RouterTools: []string{"dispatch_task", "terminal_exec"},
	})
	if _, err := rt.Handle(context.Background(), ChannelEvent{ID: "tools", Channel: "im"}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if agent.calls != 0 {
		t.Fatalf("the decision agent was used despite an invalid toolset (calls=%d)", agent.calls)
	}
}

// fixedIDAgent returns a task with a decision-supplied id.
type fixedIDAgent struct{}

func (fixedIDAgent) Decide(context.Context, string, ChannelEvent) ([]Task, error) {
	return []Task{{ID: "fixed-id", Kind: KindReview}}, nil
}

// recordingAgent records how often it was asked to decide.
type recordingAgent struct{ calls int }

func (a *recordingAgent) Decide(context.Context, string, ChannelEvent) ([]Task, error) {
	a.calls++
	return []Task{{Kind: KindRepro}}, nil
}

// TestSharedContextCapsStoredEventBody: the snapshot truncates when rendering,
// so keeping a megabyte body per event would be memory spent for nothing.
func TestSharedContextCapsStoredEventBody(t *testing.T) {
	shared := NewSharedContext()
	shared.RecordEvent(ChannelEvent{ID: "big", Channel: "im", Body: strings.Repeat("x", 64<<10)})
	shared.mu.Lock()
	got := len(shared.events[0].Body)
	shared.mu.Unlock()
	if got > maxStoredEventBodyBytes+len("…") {
		t.Fatalf("stored body = %d bytes, want <= %d", got, maxStoredEventBodyBytes)
	}
}

// TestRouterScreensNoiseBeforeDeciding: stage 1 must stop noise before it costs
// a dedupe slot, a shared-context entry or a decision.
func TestRouterScreensNoiseBeforeDeciding(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher: dispatcher,
		Filter:     RuleFilter{MentionNames: []string{"vetta"}},
		Context:    NewSharedContext(),
	})
	handled, err := rt.Handle(context.Background(), ChannelEvent{ID: "noise-1", Channel: "im", Body: "+1"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !handled.Filtered {
		t.Fatalf("social noise was not filtered: %+v", handled)
	}
	if handled.FilterReason == "" {
		t.Fatal("filtered event has no reason")
	}
	if got := len(dispatcher.recorded()); got != 0 {
		t.Fatalf("a filtered event dispatched %d task(s)", got)
	}
	if snapshot := rt.Context().Snapshot(); contains(snapshot, "noise-1") {
		t.Fatalf("a filtered event was recorded in the shared context:\n%s", snapshot)
	}
}

// TestRouterScreensInUnmentionedCIFailure: the proactive path — nobody @s the
// agent, the build is red, the router still dispatches.
func TestRouterScreensInUnmentionedCIFailure(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher: dispatcher,
		Filter:     RuleFilter{MentionNames: []string{"vetta"}},
	})
	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID:       "ci-1",
		Channel:  "github",
		Actor:    "github-actions[bot]",
		Subject:  "workflow_run completed",
		Body:     "Build failed: TestRouter flaked",
		Metadata: map[string]string{"github_event": "workflow_run"},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if handled.Filtered {
		t.Fatalf("an unmentioned CI failure was screened out: %+v", handled)
	}
	recorded := dispatcher.recorded()
	if len(recorded) != 1 {
		t.Fatalf("dispatched %d tasks, want 1", len(recorded))
	}
	if recorded[0].Kind != KindRepro {
		t.Fatalf("kind = %q, want repro (a failing build is a repro task)", recorded[0].Kind)
	}
	if got := recorded[0].Metadata["channel"]; got != "github" {
		t.Fatalf("task channel = %q, want github", got)
	}
}

// TestRouterDeliversAsyncCallbackToOriginChannel: an async completion is shipped
// back to the channel that asked, and must not start another job (that would be
// an unbounded loop of paid runs).
func TestRouterDeliversAsyncCallbackToOriginChannel(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	notifier := &recordingNotifier{}
	rt := New(RouterOptions{Dispatcher: dispatcher, Notifier: notifier})

	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID:      "callback:job-1",
		Channel: "callback",
		Kind:    KindCallback,
		Subject: "async job finished: done",
		Body:    "连接池上限已调整为 50。",
		Metadata: map[string]string{
			"job_id":         "job-1",
			"operation":      "repro",
			"status":         "done",
			"origin_channel": "im",
		},
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(handled.TaskIDs) != 0 || len(dispatcher.recorded()) != 0 {
		t.Fatal("a callback event dispatched a task; the loop would never end")
	}

	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.channels) != 1 || notifier.channels[0] != "im" {
		t.Fatalf("notified channels = %v, want [im]", notifier.channels)
	}
	if !contains(notifier.texts[0], "连接池上限已调整为 50") {
		t.Fatalf("callback output was not delivered: %q", notifier.texts[0])
	}
}

// TestRouterFormatsResultPerChannel: the same result renders as a short IM nudge
// and as a structured report for GitHub.
func TestRouterFormatsResultPerChannel(t *testing.T) {
	long := strings.Repeat("根因是连接池耗尽，需要上调上限并加超时。", 30)
	for _, tc := range []struct {
		channel string
		assert  func(t *testing.T, text string)
	}{
		{
			channel: "im",
			assert: func(t *testing.T, text string) {
				if words := CountWords(text); words > defaultIMWordBudget {
					t.Fatalf("IM reply has %d words, want <= %d", words, defaultIMWordBudget)
				}
			},
		},
		{
			channel: "github",
			assert: func(t *testing.T, text string) {
				for _, heading := range []string{"## 背景", "## 改动说明", "## 验证结果"} {
					if !contains(text, heading) {
						t.Fatalf("GitHub report is missing %q:\n%s", heading, text)
					}
				}
			},
		},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			dispatcher := &fakeDispatcher{}
			notifier := &recordingNotifier{}
			rt := New(RouterOptions{Dispatcher: dispatcher, Notifier: notifier})
			handled, err := rt.Handle(context.Background(), ChannelEvent{ID: "fmt-" + tc.channel, Channel: tc.channel, Body: "fix it"})
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			rt.OnTaskResult(Result{TaskID: handled.TaskIDs[0], Kind: KindRepro, Status: StatusOK, Output: long})

			notifier.mu.Lock()
			defer notifier.mu.Unlock()
			if len(notifier.texts) != 1 {
				t.Fatalf("notified %d times, want 1", len(notifier.texts))
			}
			tc.assert(t, notifier.texts[0])
		})
	}
}

// TestPlanForRanksByKind: stage 2 must turn structure into priority, so a failed
// rollout outranks a failing build, which outranks a routine review request.
func TestPlanForRanksByKind(t *testing.T) {
	cases := []struct {
		name     string
		ev       ChannelEvent
		wantKind string
		wantPrio int
		worth    bool
	}{
		{"deploy failure", ChannelEvent{Kind: KindDeploy}, KindRepro, 9, true},
		{"ci failure", ChannelEvent{Kind: KindCI}, KindRepro, 8, true},
		{"issue", ChannelEvent{Kind: KindIssue, Subject: "PR #2"}, KindReview, 5, true},
		{"review keyword", ChannelEvent{Kind: KindChat, Body: "please review"}, KindReview, 6, true},
		{"bug keyword", ChannelEvent{Kind: KindChat, Body: "login panic"}, KindRepro, 7, true},
		{"callback is not dispatched", ChannelEvent{Kind: KindCallback}, "", 0, false},
		{"chat default", ChannelEvent{Kind: KindChat, Body: "hello"}, KindRepro, ruleTaskPriority, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, priority, worth := (RuleRouterAgent{}).planFor(tc.ev)
			if worth != tc.worth || kind != tc.wantKind || priority != tc.wantPrio {
				t.Fatalf("planFor = (%q, %d, %v), want (%q, %d, %v)",
					kind, priority, worth, tc.wantKind, tc.wantPrio, tc.worth)
			}
		})
	}
}

// TestRouterStageTwoCanRefuseWork: passing stage 1 does not guarantee a task.
// The callback event is delivered, and a decision to dispatch nothing is a
// success (no error, no phantom dedupe entry).
func TestRouterStageTwoCanRefuseWork(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{Dispatcher: dispatcher, Context: NewSharedContext()})

	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "cb-refuse", Channel: "callback", Kind: KindCallback,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(handled.TaskIDs) != 0 || len(dispatcher.recorded()) != 0 {
		t.Fatal("stage 2 dispatched a task for a callback event")
	}
	if !rt.Context().IsDuplicate("cb-refuse") {
		t.Fatal("the callback was not deduplicated")
	}
}

// TestStageTwoRefusesUnaddressedChat: with handles configured, a chat message
// that neither names the agent nor asks for anything is not work. Without this
// branch stage 2 could only re-rank, never decide — the "two-stage" intake would
// be one stage with a comment.
func TestStageTwoRefusesUnaddressedChat(t *testing.T) {
	agent := RuleRouterAgent{MentionNames: []string{"vetta"}}
	if _, _, worth := agent.planFor(ChannelEvent{Kind: KindChat, Channel: "im", Body: "hello everyone"}); worth {
		t.Fatal("stage 2 dispatched an unaddressed chat message")
	}
	kind, _, worth := agent.planFor(ChannelEvent{Kind: KindChat, Channel: "im", Body: "@vetta 帮我看看这个"})
	if !worth || kind != KindRepro {
		t.Fatalf("addressed chat = (%q, %v), want an addressed repro task", kind, worth)
	}
	// A structural kind never depends on wording.
	if _, _, worth := agent.planFor(ChannelEvent{Kind: KindCI}); !worth {
		t.Fatal("stage 2 refused a CI outcome")
	}
}

// TestRuleFilterAdmitsMentionWithoutConfiguredHandles: the default deployment has
// no mention_names, and an explicit "@bot" there must still count. Treating
// "no configured names" as "nobody can address us" silently drops the one class
// of message that is certainly meant for the agent.
func TestRuleFilterAdmitsMentionWithoutConfiguredHandles(t *testing.T) {
	verdict, err := (RuleFilter{}).Screen(context.Background(), ChannelEvent{
		Channel: "im", Body: "@assistant 把这个 CSV 转成 JSON",
	})
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}
	if !verdict.Relevant {
		t.Fatalf("an @ mention was dropped with no handles configured: %+v", verdict)
	}
}

// TestRuleFilterAdmitsStructuralKinds: a successful pipeline or deployment is a
// signal by type. Dropping it on "no keyword" is how a workflow notification
// disappears.
func TestRuleFilterAdmitsStructuralKinds(t *testing.T) {
	for _, ev := range []ChannelEvent{
		{Channel: "github", Metadata: map[string]string{"github_event": "deployment_status"}, Body: "deployed to prod"},
		{Channel: "github", Metadata: map[string]string{"github_event": "workflow_run"}, Body: "completed"},
	} {
		verdict, err := (RuleFilter{}).Screen(context.Background(), ev)
		if err != nil {
			t.Fatalf("Screen: %v", err)
		}
		if !verdict.Relevant {
			t.Fatalf("structural event was screened out: %+v", verdict)
		}
	}
}
