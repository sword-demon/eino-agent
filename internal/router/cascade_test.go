package router

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRuleClassifierRoutesByEvidence(t *testing.T) {
	cases := []struct {
		name     string
		evidence EvidenceVerdict
		want     Route
		minScore float64
	}{
		{"stack trace is enough", EvidenceVerdict{Kinds: []EvidenceKind{EvidenceStackTrace}}, RouteDirect, 0.9},
		{"repro steps are enough", EvidenceVerdict{Kinds: []EvidenceKind{EvidenceReproSteps}}, RouteDirect, 0.79},
		{"log plus id corroborate", EvidenceVerdict{Kinds: []EvidenceKind{EvidenceLogLine, EvidenceRequestID}}, RouteDirect, 0.65},
		{"request id alone is weak", EvidenceVerdict{Kinds: []EvidenceKind{EvidenceRequestID}}, RouteEscalate, 0.5},
		{"log line alone is weak", EvidenceVerdict{Kinds: []EvidenceKind{EvidenceLogLine}}, RouteEscalate, 0.6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, err := (RuleClassifier{}).Classify(context.Background(), ChannelEvent{}, tc.evidence)
			if err != nil {
				t.Fatalf("Classify: %v", err)
			}
			if decision.Route != tc.want {
				t.Fatalf("route = %q, want %q (%s)", decision.Route, tc.want, decision.Reason)
			}
			if decision.Confidence < tc.minScore {
				t.Fatalf("confidence = %v, want >= %v", decision.Confidence, tc.minScore)
			}
			if decision.Reason == "" {
				t.Fatal("decision has no reason")
			}
		})
	}
}

func TestRuleClassifierRespectsThreshold(t *testing.T) {
	evidence := EvidenceVerdict{Kinds: []EvidenceKind{EvidenceLogLine}} // 0.6
	strict, err := (RuleClassifier{Threshold: 0.9}).Classify(context.Background(), ChannelEvent{}, evidence)
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if strict.Route != RouteEscalate {
		t.Fatalf("route = %q with threshold 0.9, want escalate", strict.Route)
	}
	lenient, err := (RuleClassifier{Threshold: 0.5}).Classify(context.Background(), ChannelEvent{}, evidence)
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if lenient.Route != RouteDirect {
		t.Fatalf("route = %q with threshold 0.5, want direct", lenient.Route)
	}
	// An out-of-range threshold falls back to the default rather than routing on
	// a meaningless number.
	if _, err := (RuleClassifier{Threshold: 7}).Classify(context.Background(), ChannelEvent{}, evidence); err != nil {
		t.Fatalf("Classify with invalid threshold: %v", err)
	}
}

// failingClassifier always errors, standing in for a misconfigured or crashed
// light classifier.
type failingClassifier struct{}

func (failingClassifier) Classify(context.Context, ChannelEvent, EvidenceVerdict) (CascadeDecision, error) {
	return CascadeDecision{}, errors.New("classifier unavailable")
}

// TestCascadeFailsTowardsTheWorker: a broken classifier must escalate. Skipping
// the strong path on an error would trade a saved call for a possibly wrong
// answer.
func TestCascadeFailsTowardsTheWorker(t *testing.T) {
	rt := New(RouterOptions{Classifier: failingClassifier{}})
	decision := rt.classifyForCascade(context.Background(), ChannelEvent{ID: "e"}, EvidenceVerdict{Sufficient: true})
	if decision.Route != RouteEscalate {
		t.Fatalf("route = %q, want escalate on classifier failure", decision.Route)
	}
}

// TestRouterClarifiesInsteadOfDispatching: a bare complaint is answered with the
// template and no task is queued, and the counter records the saving.
func TestRouterClarifiesInsteadOfDispatching(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	notifier := &recordingNotifier{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		Notifier:     notifier,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
	})

	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "vague", Channel: "im", Body: "登录页打不开，报错了",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if handled.Clarification != ClarificationTemplate {
		t.Fatalf("clarification = %q, want the template", handled.Clarification)
	}
	if got := len(dispatcher.recorded()); got != 0 {
		t.Fatalf("a report without evidence dispatched %d task(s)", got)
	}
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.texts) != 1 || notifier.texts[0] != ClarificationTemplate {
		t.Fatalf("notified %v, want the clarification template", notifier.texts)
	}
	if got := rt.Stats().GateRejected; got != 1 {
		t.Fatalf("gateRejected = %d, want 1", got)
	}
}

// TestRouterDispatchesWithEvidenceAndRoutes: evidence passes the gate, the
// classifier stamps the route on the task, and escalation carries the higher
// priority.
func TestRouterDispatchesWithEvidenceAndRoutes(t *testing.T) {
	cases := []struct {
		name                string
		body                string
		wantRoute           string
		wantPriorityAtLeast int
	}{
		{"stack trace goes direct", "panic: nil map write\n\tmain.go:12", string(RouteDirect), 5},
		{"weak evidence escalates", "request_id=abc123 报错了", string(RouteEscalate), 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dispatcher := &fakeDispatcher{}
			rt := New(RouterOptions{
				Dispatcher:   dispatcher,
				EvidenceGate: RuleEvidenceGate{},
				Classifier:   RuleClassifier{},
			})
			handled, err := rt.Handle(context.Background(), ChannelEvent{ID: "sig", Channel: "im", Body: tc.body})
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if len(handled.TaskIDs) != 1 {
				t.Fatalf("task ids = %v, want one", handled.TaskIDs)
			}
			recorded := dispatcher.recorded()
			if got := recorded[0].Metadata[cascadeMetadataKey]; got != tc.wantRoute {
				t.Fatalf("cascade = %q, want %q", got, tc.wantRoute)
			}
			if recorded[0].Priority < tc.wantPriorityAtLeast {
				t.Fatalf("priority = %d, want >= %d", recorded[0].Priority, tc.wantPriorityAtLeast)
			}
			if strings.TrimSpace(recorded[0].Metadata["evidence"]) == "" {
				t.Fatal("task carries no evidence summary")
			}
		})
	}
}

// TestRouterStatsEscalationRatio: the double-paid share has to be readable, or
// nobody can tell whether the cascade is saving anything.
func TestRouterStatsEscalationRatio(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
	})
	// one direct (stack trace) and one escalated (request id only)
	rt.Handle(context.Background(), ChannelEvent{ID: "d", Channel: "im", Body: "panic: boom\n\tx.go:1"})
	rt.Handle(context.Background(), ChannelEvent{ID: "e", Channel: "im", Body: "request_id=zz 报错了"})

	stats := rt.Stats()
	if stats.CascadeDirect != 1 || stats.CascadeEscalated != 1 {
		t.Fatalf("stats = %+v, want 1 direct and 1 escalated", stats)
	}
	if ratio := stats.EscalationRatio(); ratio != 0.5 {
		t.Fatalf("escalation ratio = %v, want 0.5", ratio)
	}
}

// TestReviewRequestIsNotGated: a review request that happens to mention an error
// must not be asked for a stack trace. The predicate mirrors the decision's
// ordering so the two cannot drift.
func TestReviewRequestIsNotGated(t *testing.T) {
	cases := []struct {
		name string
		ev   ChannelEvent
		want bool
	}{
		{"review of an error report", ChannelEvent{Kind: KindChat, Body: "请 review 这个报错处理"}, false},
		{"pr with panic log", ChannelEvent{Kind: KindIssue, Body: "panic in the diff"}, false},
		{"bare error report", ChannelEvent{Kind: KindChat, Body: "登录报错了"}, true},
		// A pipeline outcome is evidence in itself; the log is behind the run id,
		// not in the payload.
		{"ci failure is self-evidencing", ChannelEvent{Kind: KindCI, Body: "build failed"}, false},
		{"plain request", ChannelEvent{Kind: KindChat, Body: "帮我把 CSV 转成 JSON"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldGateForEvidence(tc.ev); got != tc.want {
				t.Fatalf("shouldGateForEvidence(%q) = %v, want %v", tc.ev.Body, got, tc.want)
			}
		})
	}
}

// TestDirectRouteDispatchesLiteKind: the direct route must change the execution
// budget, not just a metadata label — that is what makes it cheaper.
func TestDirectRouteDispatchesLiteKind(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
	})
	if _, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "lite", Channel: "im", Body: "panic: boom\n\tmain.go:12",
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	recorded := dispatcher.recorded()
	if len(recorded) != 1 {
		t.Fatalf("tasks = %d, want 1", len(recorded))
	}
	if recorded[0].Kind != KindReproLite {
		t.Fatalf("direct route kind = %q, want %q", recorded[0].Kind, KindReproLite)
	}
	if recorded[0].Metadata[cascadeMetadataKey] != string(RouteDirect) {
		t.Fatalf("cascade = %q, want direct", recorded[0].Metadata[cascadeMetadataKey])
	}
}

// TestWeakEvidenceKeepsTheFullKind: escalation must run the expensive worker, with
// its scouts and full iteration budget.
func TestWeakEvidenceKeepsTheFullKind(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
	})
	if _, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "full", Channel: "im", Body: "request_id=abc 报错了",
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	recorded := dispatcher.recorded()
	if recorded[0].Kind != KindRepro {
		t.Fatalf("escalated kind = %q, want %q", recorded[0].Kind, KindRepro)
	}
	if recorded[0].Metadata[cascadeMetadataKey] != string(RouteEscalate) {
		t.Fatalf("cascade = %q, want escalate", recorded[0].Metadata[cascadeMetadataKey])
	}
}

// TestGateCoversCommonChineseBugPhrasing: the vocabulary has to cover what people
// actually write, not only the words a developer would use.
func TestGateCoversCommonChineseBugPhrasing(t *testing.T) {
	for _, body := range []string{
		"这个页面打不开", "接口 500 了", "页面白屏", "点击没反应", "上传卡住",
	} {
		if !shouldGateForEvidence(ChannelEvent{Kind: KindChat, Body: body}) {
			t.Fatalf("%q does not trigger the gate; it would be dispatched at full price", body)
		}
	}
}

// TestIssueWithPanicIsReviewedNotReproduced: a pull request mentioning a panic is
// the thing being reviewed, not a defect report about the service.
func TestIssueWithPanicIsReviewedNotReproduced(t *testing.T) {
	kind, _, worth := (RuleRouterAgent{}).planFor(ChannelEvent{
		Kind: KindIssue, Channel: "github", Body: "panic in the new handler",
	})
	if !worth || kind != KindReview {
		t.Fatalf("planFor = (%q, %v), want a review task", kind, worth)
	}
	if shouldGateForEvidence(ChannelEvent{Kind: KindIssue, Body: "panic in the diff"}) {
		t.Fatal("a review request was gated for evidence")
	}
}

// TestBareNumbersAreNotFailureSignals: "500" must not match "5000" or "15000".
// The status-code pattern is word-bounded; the word list is not, so numbers stay
// out of it. Otherwise harmless chat gets interrogated for a stack trace.
func TestBareNumbersAreNotFailureSignals(t *testing.T) {
	for _, body := range []string{
		"这个月预算 5000，还行",
		"端口 5000 被占了",
		"issue #500 已经关了",
		"项目有 15000 行代码",
	} {
		if shouldGateForEvidence(ChannelEvent{Kind: KindChat, Body: body}) {
			t.Fatalf("%q was treated as a defect report", body)
		}
	}
	// A real status code still counts.
	for _, body := range []string{"接口 500 了", "返回 502 bad gateway", "503 服务不可用"} {
		if !isErrorIntent(ChannelEvent{Body: body}) {
			t.Fatalf("%q was not recognised as a failure", body)
		}
	}
}

// TestQuestionsAreAnsweredNotInterrogated: asking how to fix an error is not a
// defect report that omitted evidence.
func TestQuestionsAreAnsweredNotInterrogated(t *testing.T) {
	for _, body := range []string{
		"这个报错怎么解决",
		"接口 500 怎么办？",
		"how to fix this error?",
	} {
		if shouldGateForEvidence(ChannelEvent{Kind: KindChat, Body: body}) {
			t.Fatalf("question %q was gated", body)
		}
	}
	// A bare statement of failure, with no question, is still gated.
	if !shouldGateForEvidence(ChannelEvent{Kind: KindChat, Body: "接口 500 了，页面白屏"}) {
		t.Fatal("a defect statement was not gated")
	}
}

// TestInconclusiveLitePassEscalatesOnce: a cheap pass that admits it could not
// finish must hand over to the full worker, and the follow-up must not escalate
// again — otherwise a report would bounce between budgets forever.
func TestInconclusiveLitePassEscalatesOnce(t *testing.T) {
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
	})
	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "lite-handover", Channel: "im",
		Body: "登录报错。复现步骤：1. 打开页面 2. 点击保存", // error + steps → direct → lite
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	liteID := handled.TaskIDs[0]
	if got := dispatcher.recorded()[0].Kind; got != KindReproLite {
		t.Fatalf("kind = %q, want lite", got)
	}

	// The lite worker admits it cannot finish.
	rt.OnTaskResult(Result{
		TaskID: liteID, Kind: KindReproLite, Status: StatusOK,
		Output: "需要完整复现：缺少失败时的服务端日志。",
	})

	recorded := dispatcher.recorded()
	if len(recorded) != 2 {
		t.Fatalf("tasks = %d, want the lite run plus one follow-up", len(recorded))
	}
	followUp := recorded[1]
	if followUp.Kind != KindRepro {
		t.Fatalf("follow-up kind = %q, want the full worker", followUp.Kind)
	}
	if followUp.Metadata[escalatedFromKey] == "" {
		t.Fatal("follow-up is not marked as an escalation; it could escalate again")
	}
	if followUp.Priority < 8 {
		t.Fatalf("follow-up priority = %d, want >= 8", followUp.Priority)
	}

	// The follow-up itself is inconclusive too — no third task may appear.
	rt.OnTaskResult(Result{
		TaskID: followUp.ID, Kind: KindRepro, Status: StatusOK,
		Output: "需要完整复现：仍缺日志。",
	})
	if got := len(dispatcher.recorded()); got != 2 {
		t.Fatalf("tasks = %d after the follow-up; escalation must stop after one hop", got)
	}
}

// TestInconclusiveLiteOutputIsNotCached: caching the hand-over would make the
// half-answer permanent and prevent any later full run.
func TestInconclusiveLiteOutputIsNotCached(t *testing.T) {
	embedder := &stubEmbedder{vectors: map[string][]float64{"登录报错 复现步骤：1. 打开 2. 保存": {1, 0}}}
	dispatcher := &fakeDispatcher{}
	rt := New(RouterOptions{
		Dispatcher:   dispatcher,
		EvidenceGate: RuleEvidenceGate{},
		Classifier:   RuleClassifier{},
		Embedder:     embedder,
		Cache:        NewSemanticCache(CacheOptions{}),
	})

	handled, err := rt.Handle(context.Background(), ChannelEvent{
		ID: "no-cache", Channel: "im", Subject: "登录报错", Body: "复现步骤：1. 打开 2. 保存",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	rt.OnTaskResult(Result{
		TaskID: handled.TaskIDs[0], Kind: KindReproLite, Status: StatusOK,
		Output: "信息不足，需要完整复现。",
	})
	if got := rt.Cache().Len(); got != 0 {
		t.Fatalf("cache holds %d entries after an inconclusive lite pass, want 0", got)
	}
}
