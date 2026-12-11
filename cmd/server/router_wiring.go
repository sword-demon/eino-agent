package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	einoEmbedding "github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/components/model"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/agent"
	"eino-agent/internal/config"
	"eino-agent/internal/router"
	"eino-agent/internal/worker"
)

// Worker instructions. Each kind is a full agent with its own context, so the
// instruction can assume it owns the task end to end.
const (
	reproLiteWorkerInstruction = "你负责快速确认外部渠道报告的问题。报告已自带定位线索（堆栈/日志/请求 ID/复现步骤之一），" +
		"因此不要从零搜索：先核对线索指向的代码位置，再给出一句话结论与需要进一步调查的点。" +
		"信息不足以定位时明确说“需要完整复现”，不要猜测。回答用中文，结论先行，控制在必要范围内。"
	reproWorkerInstruction = "你负责复现外部渠道报告的问题。先用工作区工具定位相关代码，再给出可执行的最小复现步骤和受影响的文件行号；" +
		"无法复现时明确说明尝试过的路径与缺少的信息。回答用中文，结论先行。"
	reviewWorkerInstruction = "你负责审查外部渠道提交的代码变更或代码问题。先确认涉及的文件与模块，再按风险从高到低列出问题，" +
		"每条给出文件行号与修改建议；没有发现问题时明确说明检查过的范围。回答用中文，结论先行。"
)

// defaultWorkerIterations bounds one worker run. Workers are background
// agents, so the budget is lower than the interactive main agent's.
const defaultWorkerIterations = 12

// liteWorkerIterations bounds the cheap reproduction pass. The cascade routes a
// report here only when its evidence already pins the failure, so the worker
// needs a few turns to confirm and report, not a full investigation. This number
// is the actual cost saving of the direct route.
const liteWorkerIterations = 3

// workerRunnerSpec is one task kind's execution budget. The lite kind exists so
// the cascade's "direct" decision changes the price, not just a label.
type workerRunnerSpec struct {
	kind        string
	instruction string
	iterations  int
	// withScout attaches the sub-agent scouts. The lite pass runs without them:
	// its evidence is already located, and a scout would be another model call.
	withScout bool
}

// workerRunnerSpecs is the single source of truth for what the router may
// dispatch. A kind missing here fails at Dispatch time, so adding a kind to the
// cascade means adding it here.
func workerRunnerSpecs() []workerRunnerSpec {
	return []workerRunnerSpec{
		{kind: router.KindRepro, instruction: reproWorkerInstruction, iterations: defaultWorkerIterations, withScout: true},
		{kind: router.KindReproLite, instruction: reproLiteWorkerInstruction, iterations: liteWorkerIterations, withScout: false},
		{kind: router.KindReview, instruction: reviewWorkerInstruction, iterations: defaultWorkerIterations, withScout: true},
	}
}

// Sub-agent instructions. A worker owns its task end to end, so its sub-agents
// are narrow scouts: they locate and summarise evidence, the worker decides.
const (
	locatorInstruction = "你负责在工作区内定位与问题相关的文件、函数和调用链。" +
		"先扫描再读取，只报告证据（相对路径 + 行号 + 一句话说明），不下结论、不改文件。"
	diffScoutInstruction = "你负责确认一次代码变更涉及的文件、模块与影响范围。" +
		"先看 git 状态与相关文件，再列出受影响入口与风险点（相对路径 + 行号），不下结论、不改文件。"
)

// workerSubAgents returns the sub-agents exposed to one worker kind. Each kind
// gets its own scout so a repro run and a review run never share a sub-agent
// name — the ADK wraps them as tools on that worker's agent, and a duplicate
// name would make the tool routing ambiguous.
func workerSubAgents(ctx context.Context, kind string, tools []einoTool.BaseTool) []agent.SubAgent {
	// A scout locates evidence; it must not start background work of its own.
	// A nested async job would have no origin channel to report to and would
	// outlive the task that spawned it, so the async tools stay on the worker.
	scoutTools := withoutAsyncTools(ctx, tools)
	switch kind {
	case router.KindReview:
		return []agent.SubAgent{{
			Name:          "diff_scout",
			Description:   "确认变更涉及的文件、模块与影响范围（只读）",
			Instruction:   diffScoutInstruction,
			MaxIterations: 6,
			Tools:         scoutTools,
		}}
	default:
		return []agent.SubAgent{{
			Name:          "code_locator",
			Description:   "定位与问题相关的文件、函数和调用链（只读）",
			Instruction:   locatorInstruction,
			MaxIterations: 6,
			Tools:         scoutTools,
		}}
	}
}

// notifierTimeout bounds one result push to a channel.
const notifierTimeout = 10 * time.Second

// assembleRouter builds the whole event-router stack: the shared context, a
// worker pool with one agent per task kind, the router and its webhook gateway.
//
// The two layers are joined here and nowhere else. worker and router each
// define their own Task/Result shapes precisely so neither imports the other;
// the conversion lives in the adapters below.
func assembleRouter(
	cfg config.RouterConfig,
	logger *slog.Logger,
	chatModel model.BaseModel[*schema.Message],
	workerTools []einoTool.BaseTool,
	asyncLayer *asyncStack,
	embedder router.Embedder,
	modelVersion string,
) (http.Handler, http.Handler, *router.Router, func(), error) {
	ctx := context.Background()

	// The async layer comes first: its tools must exist before the worker
	// runners are built, because a worker reaches async_start/async_stop
	// through its own toolset. The copy keeps the caller's slice intact — it is
	// shared with the interactive agent, whose toolset must not change.
	// The async layer is built by the caller (main) so the interactive agent can
	// carry the same async_start/async_stop tools. A nil layer means the feature
	// is off: build one here so the wiring stays usable on its own.
	if asyncLayer == nil {
		asyncLayer = newAsyncStack(logger)
	}
	asyncTools, err := asyncLayer.tools()
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("build async tools: %w", err)
	}
	workerTools = append(append([]einoTool.BaseTool(nil), workerTools...), asyncTools...)

	runners := make(worker.Registry, len(workerRunnerSpecs()))
	for _, spec := range workerRunnerSpecs() {
		runner, buildErr := buildWorkerRunner(ctx, chatModel, spec, workerTools, logger)
		if buildErr != nil {
			return nil, nil, nil, nil, fmt.Errorf("build %s worker: %w", spec.kind, buildErr)
		}
		runners[spec.kind] = runner
	}

	shared := router.NewSharedContext()

	// The pool's result sink and the router reference each other: results need
	// the router to reach the shared context, and the router needs the pool to
	// dispatch. Binding the router through a variable keeps the cycle local and
	// safe, because Sink only fires after a task has been dispatched (by which
	// time the router exists).
	var rt *router.Router

	// deliverResult is the result path: record the outcome, notify the channel,
	// close an async ledger entry. It runs on an intake worker (or inline when no
	// intake is installed) — never on the pool's own sink goroutine, which the
	// pool waits on before decrementing its pending count.
	deliverResult := func(result worker.Result) {
		// A model-started async job is not a router task: its answer travels back
		// as a callback event (asyncLayer.complete below). Recording it here too
		// would double-notify and crowd the recent-results window.
		asyncJob := asyncLayer.isAsyncJob(result.TaskID)
		if rt != nil && !asyncJob {
			rt.OnTaskResult(router.Result{
				TaskID:     result.TaskID,
				Kind:       result.Kind,
				Status:     result.Status,
				Output:     result.Output,
				Error:      result.Error,
				Attempts:   result.Attempts,
				StartedAt:  result.StartedAt,
				FinishedAt: result.FinishedAt,
				Duration:   result.Duration,
			})
		}
		// The harness records progress from the same signal: a finished task is the
		// strongest evidence a long session is moving.
		observeHarnessResult(result)
		// A task started as an async job also closes its ledger entry, which is
		// what produces the callback event back into the router.
		asyncLayer.complete(result)
	}

	pool := worker.New(worker.PoolOptions{
		Runners:     runners,
		MaxParallel: cfg.MaxParallel,
		MaxAttempts: cfg.MaxAttempts,
		Sink: func(result worker.Result) {
			// Everything a finished task implies is backend work. Queue it so this
			// sink returns immediately: it runs before the pool decrements its
			// pending count, so anything slow here delays shutdown.
			if rt != nil {
				if intake := rt.Intake(); intake != nil {
					intake.SubmitFunc("task result", func(context.Context) {
						deliverResult(result)
					})
					return
				}
			}
			deliverResult(result)
		},
		Logger: logger,
	})

	var notifier router.Notifier
	if cfg.NotifyURL != "" {
		notifier = newHTTPNotifier(cfg.NotifyURL)
	}

	// Stage 1 of the intake: drop social noise before it costs a decision. A
	// deployment that wants every event to reach the router can turn it off.
	var eventFilter router.Filter
	if cfg.FilterEnabled {
		eventFilter = router.RuleFilter{
			MentionNames: cfg.MentionNames,
			PassChannels: []string{asyncCallbackChannel},
		}
	}

	// Cost control on the dispatch path: evidence gate, then cascade. Both are
	// rule-based, so the path that refuses a report never calls a model.
	var evidenceGate router.EvidenceGate
	var classifier router.ReproducibilityClassifier
	if cfg.EvidenceGateEnabled {
		evidenceGate = router.RuleEvidenceGate{}
		classifier = router.RuleClassifier{Threshold: cfg.CascadeThreshold}
	}

	// The semantic cache sits before the decision, so a paraphrase is answered
	// without a decision or a worker. It needs an embedder: without one there is
	// nothing to compare and the cache stays off rather than degrading silently.
	var semanticCache *router.SemanticCache
	var cacheEmbedder router.Embedder
	if cfg.SemanticCacheEnabled {
		if embedder == nil {
			logger.Warn("router semantic cache requested without an embedding backend; cache disabled")
		} else {
			semanticCache = router.NewSemanticCache(router.CacheOptions{
				MaxEntries: cfg.CacheMaxEntries,
				TTL:        time.Duration(cfg.CacheTTLHours) * time.Hour,
				Similarity: cfg.CacheSimilarity,
			})
			cacheEmbedder = embedder
		}
	}

	// Four cost layers ahead of the triage: byte fingerprint, filtered verdict,
	// budget breaker, semantic fingerprint. All are configured here and none of
	// them changes what the router decides — they decide whether it is asked.
	var triageBudget *router.Budget
	if cfg.TriageBudgetTokens > 0 {
		triageBudget = router.NewBudget(router.BudgetOptions{
			Window:      time.Duration(cfg.TriageWindowMinutes) * time.Minute,
			Limit:       cfg.TriageBudgetTokens,
			SoftRatio:   cfg.TriageSoftRatio,
			HardRatio:   cfg.TriageHardRatio,
			CostPerCall: cfg.TriageCostPerCall,
			Whitelist:   cfg.TriageWhitelist,
		})
	}
	// The model triage is wired as the rule screen for now: this deployment has no
	// separate screening model, and the seam is what lets one be added without
	// touching the router. The budget and the duplicate layers are already
	// meaningful around it.
	var triage router.Triage

	rt = router.New(router.RouterOptions{
		Channels: []router.Channel{
			&router.IMChannel{Secret: cfg.IMSecret},
			&router.GitHubChannel{Secret: cfg.GitHubSecret},
			&router.EmailChannel{Secret: cfg.EmailSecret},
		},
		Context: shared,
		// Stage 2 lives in the decision agent, which also ranks urgency.
		Dispatcher: &poolDispatcher{pool: pool},
		Filter:     eventFilter,
		// Output shape follows the channel: a chat nudge, a structured hand-off.
		Formatter:    router.AdaptiveFormatter{},
		Notifier:     notifier,
		Logger:       logger,
		EvidenceGate: evidenceGate,
		Classifier:   classifier,
		Cache:        semanticCache,
		Embedder:     cacheEmbedder,
		ModelVersion: modelVersion,
		Triage:       triage,
		Budget:       triageBudget,
		Dedupe: router.DedupeOptions{
			ByteTTL:            time.Duration(cfg.DedupeByteTTLSeconds) * time.Second,
			FilteredTTL:        time.Duration(cfg.DedupeFilteredTTLSeconds) * time.Second,
			MaxEntries:         cfg.DedupeMaxEntries,
			SemanticEnabled:    cfg.SemanticDedupeEnabled && cacheEmbedder != nil,
			SemanticTTL:        time.Duration(cfg.SemanticDedupeTTLSeconds) * time.Second,
			SemanticSimilarity: cfg.SemanticDedupeSimilarity,
		},
		// Cache entries are scoped per sender. The channels carry no authenticated
		// subject, so the actor is the strongest identity available: without this,
		// every caller shares the empty scope and one tenant's answer is reused for
		// another's event.
		PermissionVersion: func(ev router.ChannelEvent) string {
			if version := strings.TrimSpace(ev.Metadata["permission_version"]); version != "" {
				return version
			}
			// Channel-qualified: "alice" on IM and "alice" on GitHub are not
			// necessarily the same principal, and a shared cache scope across them
			// would hand one person's answer to another.
			actor := strings.TrimSpace(ev.Actor)
			if actor == "" {
				return ""
			}
			return strings.TrimSpace(ev.Channel) + ":" + actor
		},
	})

	// Asynchronous intake: events are accepted with a job id and processed off the
	// request path. It also decouples the worker's result sink from the decision,
	// which is what keeps shutdown bounded.
	intake := router.NewIntake(rt, router.IntakeOptions{
		Workers:      cfg.IntakeWorkers,
		QueueSize:    cfg.IntakeQueueSize,
		Timeout:      time.Duration(cfg.IntakeTimeoutSeconds) * time.Second,
		DrainTimeout: time.Duration(cfg.IntakeDrainTimeoutSeconds) * time.Second,
		Jobs: router.JobLimits{
			MaxEntries: cfg.JobMaxEntries,
			TTL:        time.Duration(cfg.JobTTLHours) * time.Hour,
		},
		Logger: logger,
	})
	rt.SetIntake(intake)

	// Both halves of the async layer exist now. Binding later than this would
	// race a fast job: its completion would arrive with no router to report to.
	asyncLayer.bind(pool, rt)

	if cfg.FilterEnabled && len(cfg.MentionNames) == 0 {
		// Without handles, only an explicit "@name" marks a message as addressed,
		// and every unkeyworded chat message is screened out. That is a
		// defensible default, but it is surprising enough to be worth a line in
		// the log at startup.
		logger.Warn("event router filters chat without configured mention_names; " +
			"set router.mention_names so addressed messages are recognised")
	}

	logger.Info("event router assembled",
		"kinds", []string{router.KindRepro, router.KindReview},
		"max_parallel", cfg.MaxParallel,
		"max_attempts", cfg.MaxAttempts,
		"im_enabled", cfg.IMSecret != "",
		"github_enabled", cfg.GitHubSecret != "",
		"email_enabled", cfg.EmailSecret != "",
		"notify", cfg.NotifyURL != "",
		"filter", cfg.FilterEnabled,
		"mention_names", cfg.MentionNames,
		"evidence_gate", cfg.EvidenceGateEnabled,
		"cascade_threshold", cfg.CascadeThreshold,
		"semantic_cache", semanticCache != nil,
		"dedupe_byte_ttl", cfg.DedupeByteTTLSeconds,
		"dedupe_filtered_ttl", cfg.DedupeFilteredTTLSeconds,
		"semantic_dedupe", cfg.SemanticDedupeEnabled && cacheEmbedder != nil,
		"triage_budget_tokens", cfg.TriageBudgetTokens,
	)

	// Shutdown order matters: stop accepting events, let queued ones finish, then
	// stop the pool. The reverse order would dispatch into a closing pool.
	return rt.Handler(), rt.StatusHandler(), rt, func() {
		intake.Close()
		pool.Close()
	}, nil
}

// withoutAsyncTools drops the background-job tools from a toolset. Info() is the
// only way to learn a tool's name through the BaseTool interface, so an erroring
// tool is dropped too: building a scout on a toolset we cannot inspect is worse
// than building it with one tool fewer.
func withoutAsyncTools(ctx context.Context, tools []einoTool.BaseTool) []einoTool.BaseTool {
	filtered := make([]einoTool.BaseTool, 0, len(tools))
	for _, base := range tools {
		info, err := base.Info(ctx)
		if err != nil || info == nil || info.Name == "" {
			continue
		}
		if strings.HasPrefix(info.Name, "async_") {
			continue
		}
		filtered = append(filtered, base)
	}
	return filtered
}

// workerSubAgentGuidance builds the "available sub-agents" paragraph from the
// agents actually attached. The agent package's built-in paragraph names the
// interactive sub-agents, which a background worker does not have; inheriting
// it would tell the model to call tools that do not exist.
func workerSubAgentGuidance(subAgents []agent.SubAgent) string {
	if len(subAgents) == 0 {
		return ""
	}
	parts := make([]string, 0, len(subAgents))
	for _, sub := range subAgents {
		parts = append(parts, fmt.Sprintf("%s（%s）", sub.Name, sub.Description))
	}
	return "\n\n可用子 Agent：" + strings.Join(parts, "、") +
		"。需要定位代码或确认变更范围时调用对应子 Agent；" +
		"简单问题用只读工具直接处理。子 Agent 的最终回答会直接返回给你。"
}

// buildWorkerRunner wraps one agent as a worker runner: the task instruction is
// the prompt and the agent's final text is the task output. The agent is built
// with the kind's sub-agents, so a worker can delegate evidence gathering the
// same way the interactive main agent does.
func buildWorkerRunner(
	ctx context.Context,
	chatModel model.BaseModel[*schema.Message],
	spec workerRunnerSpec,
	tools []einoTool.BaseTool,
	logger *slog.Logger,
) (worker.Runner, error) {
	var subAgents []agent.SubAgent
	if spec.withScout {
		subAgents = workerSubAgents(ctx, spec.kind, tools)
	}
	workerAgent, err := agent.NewWithSubAgentsAndOptions(ctx, chatModel, spec.instruction, spec.iterations, tools, agent.Options{
		SubAgentInstruction: workerSubAgentGuidance(subAgents),
	}, subAgents...)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(subAgents))
	for _, sub := range subAgents {
		names = append(names, sub.Name)
	}
	logger.Info("worker runner built",
		"kind", spec.kind, "iterations", spec.iterations,
		"tools", len(tools), "sub_agents", names)
	return worker.RunnerFunc(func(ctx context.Context, task worker.Task) (string, error) {
		return workerAgent.Chat(ctx, task.Instruction)
	}), nil
}

// poolDispatcher adapts *worker.Pool to router.Dispatcher, converting between
// the two deliberately separate Task shapes.
type poolDispatcher struct {
	pool *worker.Pool
}

// Dispatch implements router.Dispatcher.
func (d *poolDispatcher) Dispatch(ctx context.Context, task router.Task) (string, error) {
	return d.pool.Dispatch(ctx, worker.Task{
		ID:          task.ID,
		Kind:        task.Kind,
		Instruction: task.Instruction,
		Channel:     task.Channel,
		EventID:     task.EventID,
		Priority:    task.Priority,
		Metadata:    task.Metadata,
	})
}

// Close implements router.Dispatcher.
func (d *poolDispatcher) Close() { d.pool.Close() }

// httpNotifier pushes a finished-task notification to an operator-configured
// endpoint. It is the outbound half of the channel loop and deliberately does
// not know any provider SDK: a plain JSON POST is enough to bridge to one.
type httpNotifier struct {
	url    string
	client *http.Client
}

// newHTTPNotifier builds a notifier with a bounded client.
func newHTTPNotifier(url string) *httpNotifier {
	return &httpNotifier{url: url, client: &http.Client{Timeout: notifierTimeout}}
}

// Notify implements router.Notifier.
func (n *httpNotifier) Notify(ctx context.Context, channel string, text string) error {
	payload, err := json.Marshal(map[string]string{"channel": channel, "text": text})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := n.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	// Drain a bounded prefix so the connection can be reused instead of held.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode >= 300 {
		return fmt.Errorf("notify endpoint returned %d", response.StatusCode)
	}
	return nil
}

// embedAdapter narrows the embedding component to the one method the router's
// semantic cache needs, dropping the variadic options the router never passes.
type embedAdapter struct {
	inner einoEmbedding.Embedder
}

// EmbedStrings implements router.Embedder.
func (a embedAdapter) EmbedStrings(ctx context.Context, texts []string) ([][]float64, error) {
	return a.inner.EmbedStrings(ctx, texts)
}

// routerEmbedder adapts an optional embedding component for the router. A nil
// component yields a nil interface (not a typed nil), so the cache stays off
// instead of being enabled over a nil pointer.
func routerEmbedder(inner einoEmbedding.Embedder) router.Embedder {
	if inner == nil {
		return nil
	}
	return embedAdapter{inner: inner}
}
