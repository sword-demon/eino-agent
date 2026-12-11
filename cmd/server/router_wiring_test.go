package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/agent"
	"eino-agent/internal/async"
	"eino-agent/internal/config"
	"eino-agent/internal/router"
)

// echoModel is the smallest model that keeps agent construction valid: the
// wiring test never waits for a worker answer, it only proves the stack
// assembles and the gateway dispatches.
type echoModel struct{}

func (echoModel) Generate(_ context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	return schema.AssistantMessage("ok", nil), nil
}

func (echoModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{schema.AssistantMessage("ok", nil)}), nil
}

// signBody computes the HMAC-SHA256 hex digest the IM channel verifies.
func signBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// submitEvent posts one signed delivery and asserts the gateway accepted it
// asynchronously, returning the job id. The 202 is the contract: acceptance must
// not wait for the decision.
func submitEvent(t *testing.T, gateway http.Handler, channel, signatureHeader, secret, body string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/events/"+channel, strings.NewReader(body))
	if signatureHeader != "" {
		request.Header.Set(signatureHeader, signatureHeaderValue(signatureHeader, secret, body))
	}
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Data struct {
			JobID string `json:"job_id"`
			State string `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	if payload.Data.JobID == "" {
		t.Fatalf("202 carries no job id: %s", recorder.Body.String())
	}
	if payload.Data.State != "pending" {
		t.Fatalf("initial state = %q, want pending", payload.Data.State)
	}
	return payload.Data.JobID
}

// signatureHeaderValue renders the header value a channel expects.
func signatureHeaderValue(header, secret, body string) string {
	digest := signBody(secret, []byte(body))
	if header == "X-Hub-Signature-256" {
		return "sha256=" + digest
	}
	return digest
}

// awaitJob polls the status endpoint until the job reaches a terminal state.
func awaitJob(t *testing.T, status http.Handler, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		request := httptest.NewRequest(http.MethodGet, "/api/events/jobs/"+jobID, nil)
		recorder := httptest.NewRecorder()
		status.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status endpoint returned %d: %s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode status %q: %v", recorder.Body.String(), err)
		}
		switch payload.Data["state"] {
		case "succeeded", "failed":
			return payload.Data
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", jobID)
	return nil
}

func TestAssembleRouterDispatchesSignedEvent(t *testing.T) {
	const secret = "router-test-secret"
	gateway, status, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 2,
		MaxAttempts: 1,
		IMSecret:    secret,
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := `{"id":"evt-wire","sender":"alice","title":"panic on start","text":"index out of range"}`
	jobID := submitEvent(t, gateway, "im", "X-IM-Signature", secret, body)

	job := awaitJob(t, status, jobID)
	if job["state"] != "succeeded" {
		t.Fatalf("state = %v, want succeeded (%v)", job["state"], job["error"])
	}
	ids, _ := job["task_ids"].([]any)
	if len(ids) != 1 {
		t.Fatalf("task ids = %v, want exactly one", ids)
	}
}

func TestAssembleRouterRejectsUnknownSecretChannel(t *testing.T) {
	// Only IM is configured; the other channels exist but must reject every
	// delivery rather than accept an unsigned one.
	handler, _, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:  true,
		IMSecret: "router-test-secret",
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := []byte(`{"message_id":"m1","from":"a@example.com","subject":"s","text":"t"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/events/email", strings.NewReader(string(body)))
	request.Header.Set("X-Email-Signature", signBody("whatever", body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a channel without a secret", recorder.Code)
	}
}

// routerTestLogger discards logs; the wiring logs are informational only.
func routerTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestWorkerSubAgentsAreDistinctPerKind guards the worker layer's sub-agent
// integration: each task kind gets its own scout (so the ADK tool names never
// collide), every scout carries the read-only toolset it was given, and the
// guidance a worker sees names its own scouts rather than the interactive ones.
func TestWorkerSubAgentsAreDistinctPerKind(t *testing.T) {
	repro := workerSubAgents(context.Background(), router.KindRepro, nil)
	review := workerSubAgents(context.Background(), router.KindReview, nil)
	if len(repro) == 0 || len(review) == 0 {
		t.Fatalf("sub-agents per kind = %d/%d, want at least one each", len(repro), len(review))
	}
	if repro[0].Name == review[0].Name {
		t.Fatalf("both kinds use sub-agent %q; ADK tool names would collide", repro[0].Name)
	}
	for _, sub := range append(append([]agent.SubAgent(nil), repro...), review...) {
		if strings.TrimSpace(sub.Name) == "" || strings.TrimSpace(sub.Description) == "" ||
			strings.TrimSpace(sub.Instruction) == "" {
			t.Fatalf("incomplete sub-agent spec: %+v", sub)
		}
	}

	guidance := workerSubAgentGuidance(repro)
	if !strings.Contains(guidance, repro[0].Name) {
		t.Fatalf("guidance does not name the worker's own sub-agent: %q", guidance)
	}
	// The interactive sub-agents must not leak into a worker's prompt: the
	// worker does not have them, and naming them invites a call to a tool that
	// does not exist.
	for _, leaked := range []string{"repo_analyzer", "project_qa", "db_report"} {
		if strings.Contains(guidance, leaked) {
			t.Fatalf("worker guidance mentions %q, which the worker does not have", leaked)
		}
	}
	if got := workerSubAgentGuidance(nil); got != "" {
		t.Fatalf("guidance for no sub-agents = %q, want empty", got)
	}
}

// TestAssembleRouterDeliversResultBackToChannel exercises the whole loop end to
// end: signed webhook -> gateway -> router decision -> pool -> worker agent ->
// result sink -> router shared context -> notifier. Every hop in the result path
// is otherwise only covered by fakes on one side, so a dropped field in either
// adapter would go unnoticed.
func TestAssembleRouterDeliversResultBackToChannel(t *testing.T) {
	delivered := make(chan map[string]string, 4)
	notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case delivered <- payload:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer notify.Close()

	const secret = "router-test-secret"
	handler, _, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 2,
		MaxAttempts: 1,
		IMSecret:    secret,
		NotifyURL:   notify.URL,
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := `{"id":"evt-loop","sender":"alice","title":"crash on boot","text":"panic: nil map"}`
	submitEvent(t, handler, "im", "X-IM-Signature", secret, body)

	select {
	case payload := <-delivered:
		if payload["channel"] != "im" {
			t.Fatalf("notified channel = %q, want im", payload["channel"])
		}
		// The worker's answer must survive the two Task/Result conversions.
		if !strings.Contains(payload["text"], "ok") {
			t.Fatalf("notified text = %q, want the worker output", payload["text"])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the task result never reached the channel notifier")
	}
}

// TestScoutToolsetExcludesAsyncTools: a worker may start background jobs, but a
// scout sub-agent must not — a nested job would have no origin channel to report
// to and would outlive the task that spawned it.
func TestScoutToolsetExcludesAsyncTools(t *testing.T) {
	tools, err := async.NewTools(async.New(nil, async.Options{}))
	if err != nil {
		t.Fatalf("NewTools: %v", err)
	}
	if len(tools) == 0 {
		t.Fatal("no async tools to filter")
	}
	filtered := withoutAsyncTools(context.Background(), tools)
	if len(filtered) != 0 {
		t.Fatalf("withoutAsyncTools kept %d tool(s), want none", len(filtered))
	}

	// The worker's own toolset keeps them.
	stack := newAsyncStack(routerTestLogger())
	own, err := stack.tools()
	if err != nil {
		t.Fatalf("stack tools: %v", err)
	}
	if len(own) == 0 {
		t.Fatal("the async layer exposes no tools to the worker")
	}
}

// TestAssembleRouterScreensNoiseAndAdmitsUnmentionedCIFailure is the acceptance
// check for the event kernel through the real wiring: a social "+1" produces no
// work, while a red build nobody addressed produces a task.
func TestAssembleRouterScreensNoiseAndAdmitsUnmentionedCIFailure(t *testing.T) {
	const secret = "github-secret"
	gateway, status, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:       true,
		MaxParallel:   2,
		MaxAttempts:   1,
		GitHubSecret:  secret,
		FilterEnabled: true,
		MentionNames:  []string{"vetta"},
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	post := func(body, event, delivery string) string {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/events/github", strings.NewReader(body))
		request.Header.Set("X-Hub-Signature-256", "sha256="+signBody(secret, []byte(body)))
		request.Header.Set("X-GitHub-Event", event)
		request.Header.Set("X-GitHub-Delivery", delivery)
		recorder := httptest.NewRecorder()
		gateway.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("status = %d (body %s)", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Data struct {
				JobID string `json:"job_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %q: %v", recorder.Body.String(), err)
		}
		return payload.Data.JobID
	}

	noise := awaitJob(t, status, post(
		`{"action":"created","sender":{"login":"alice"},"subject":"","body":"LGTM"}`,
		"issue_comment", "d-noise"))
	if filtered, _ := noise["filtered"].(bool); !filtered {
		t.Fatalf("social noise was not filtered: %#v", noise)
	}

	ci := awaitJob(t, status, post(
		`{"action":"completed","sender":{"login":"github-actions[bot]"},"subject":"workflow_run completed","body":"Build failed: TestX flaked"}`,
		"workflow_run", "d-ci"))
	ids, _ := ci["task_ids"].([]any)
	if len(ids) != 1 {
		t.Fatalf("an unmentioned CI failure produced %d task(s), want 1: %#v", len(ids), ci)
	}
}

// TestAssembleRouterEvidenceGateAnswersWithoutWorker is the acceptance check for
// the gate through the real wiring: a complaint with no stack trace, log line,
// request id or repro steps is answered with the template and dispatched nowhere.
func TestAssembleRouterEvidenceGateAnswersWithoutWorker(t *testing.T) {
	const secret = "im-gate-secret"
	gateway, status, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:             true,
		MaxParallel:         2,
		MaxAttempts:         1,
		IMSecret:            secret,
		FilterEnabled:       true,
		MentionNames:        []string{"vetta"},
		EvidenceGateEnabled: true,
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	vague := awaitJob(t, status, submitEvent(t, gateway, "im", "X-IM-Signature", secret,
		`{"id":"vague-1","sender":"alice","title":"","text":"@vetta 登录页打不开了，报错了"}`))
	if ids, _ := vague["task_ids"].([]any); len(ids) != 0 {
		t.Fatalf("a report without evidence dispatched %v", ids)
	}
	if msg, _ := vague["clarification"].(string); msg == "" {
		t.Fatalf("no clarification was returned: %#v", vague)
	}

	trace := awaitJob(t, status, submitEvent(t, gateway, "im", "X-IM-Signature", secret,
		`{"id":"trace-1","sender":"alice","title":"","text":"@vetta panic: nil map write\n\tmain.go:12"}`))
	if ids, _ := trace["task_ids"].([]any); len(ids) != 1 {
		t.Fatalf("a report with a stack trace produced %v task(s), want 1", ids)
	}
}

// TestWorkerRunnerSpecsMakeDirectCheaper: the cascade's "direct" route must cost
// less, which means a different execution budget, not a different label. The lite
// spec runs fewer iterations and no scout sub-agent.
func TestWorkerRunnerSpecsMakeDirectCheaper(t *testing.T) {
	specs := map[string]workerRunnerSpec{}
	for _, spec := range workerRunnerSpecs() {
		specs[spec.kind] = spec
	}
	lite, ok := specs[router.KindReproLite]
	if !ok {
		t.Fatal("no runner registered for the lite kind; the direct route would fail to dispatch")
	}
	full, ok := specs[router.KindRepro]
	if !ok {
		t.Fatal("no runner registered for the full repro kind")
	}
	if lite.iterations >= full.iterations {
		t.Fatalf("lite iterations = %d, full = %d; the direct route is not cheaper",
			lite.iterations, full.iterations)
	}
	if lite.withScout {
		t.Fatal("the lite pass attaches a scout; that is another model call, not a saving")
	}
	if !full.withScout {
		t.Fatal("the full repro pass lost its scout")
	}
	if _, ok := specs[router.KindReview]; !ok {
		t.Fatal("review runner missing")
	}
}

// TestCascadeDirectKindIsRegistered: router and wiring must agree on the kind,
// otherwise the cheaper decision lands on an unregistered kind and fails.
func TestCascadeDirectKindIsRegistered(t *testing.T) {
	specs := map[string]bool{}
	for _, spec := range workerRunnerSpecs() {
		specs[spec.kind] = true
	}
	if !specs[router.KindReproLite] {
		t.Fatalf("the wiring does not register %q, which the cascade dispatches", router.KindReproLite)
	}
}

// slowNotifier delays every notification, standing in for the backend work that
// used to run inside the worker pool's result sink.
type slowNotifier struct {
	delay time.Duration
	calls atomic.Int64
}

func (n *slowNotifier) Notify(context.Context, string, string) error {
	n.calls.Add(1)
	time.Sleep(n.delay)
	return nil
}

// TestShutdownIsBoundedByTheQueueNotTheBackend is the acceptance check for the
// async rework: a slow notification chain must not stretch shutdown. Before the
// intake, the sink ran that chain on the pool's goroutine, so Close waited for it.
func TestShutdownIsBoundedByTheQueueNotTheBackend(t *testing.T) {
	notifier := &slowNotifier{delay: 1200 * time.Millisecond}
	delivered := make(chan struct{}, 4)
	notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notifier.calls.Add(1)
		time.Sleep(notifier.delay)
		select {
		case delivered <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer notify.Close()

	secret := "close-secret"
	gateway, _, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 1,
		MaxAttempts: 1,
		IMSecret:    secret,
		NotifyURL:   notify.URL,
		// A small drain bound: shutdown must not wait for the slow notifier.
		IntakeDrainTimeoutSeconds: 1,
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}

	body := `{"id":"evt-close","sender":"alice","title":"panic","text":"panic: nil map"}`
	submitEvent(t, gateway, "im", "X-IM-Signature", secret, body)

	// Let the task run so its result reaches the sink, but do not wait for the
	// (slow) notification to complete.
	time.Sleep(200 * time.Millisecond)

	started := time.Now()
	closeRouter()
	elapsed := time.Since(started)
	if elapsed > 3*time.Second {
		t.Fatalf("shutdown took %v; it must be bounded by the drain timeout, not by the notification", elapsed)
	}
}

// TestAssembleRouterDedupesTransportRepeat is the acceptance check for the first
// cost layer through the real wiring: the same delivery twice produces one task,
// and the second job says why it produced none.
func TestAssembleRouterDedupesTransportRepeat(t *testing.T) {
	const secret = "dedupe-secret"
	gateway, status, _, closeRouter, err := assembleRouter(config.RouterConfig{
		Enabled:     true,
		MaxParallel: 1,
		MaxAttempts: 1,
		IMSecret:    secret,
	}, routerTestLogger(), echoModel{}, nil, nil, nil, "test-model")
	if err != nil {
		t.Fatalf("assembleRouter: %v", err)
	}
	t.Cleanup(closeRouter)

	body := `{"id":"dup-1","sender":"alice","title":"crash","text":"panic: nil map"}`
	first := awaitJob(t, status, submitEvent(t, gateway, "im", "X-IM-Signature", secret, body))
	if ids, _ := first["task_ids"].([]any); len(ids) != 1 {
		t.Fatalf("first delivery produced %v task(s), want 1", ids)
	}

	// A provider resend: same bytes, different delivery id.
	replay := awaitJob(t, status, submitEvent(t, gateway, "im", "X-IM-Signature", secret,
		`{"id":"dup-2","sender":"alice","title":"crash","text":"panic: nil map"}`))
	if duplicate, _ := replay["duplicate"].(bool); !duplicate {
		t.Fatalf("resend was not short-circuited: %#v", replay)
	}
	if ids, _ := replay["task_ids"].([]any); len(ids) != 0 {
		t.Fatalf("resend produced %v task(s), want none", ids)
	}
}
