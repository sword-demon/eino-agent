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
	reproWorkerInstruction = "你负责复现外部渠道报告的问题。先用工作区工具定位相关代码，再给出可执行的最小复现步骤和受影响的文件行号；" +
		"无法复现时明确说明尝试过的路径与缺少的信息。回答用中文，结论先行。"
	reviewWorkerInstruction = "你负责审查外部渠道提交的代码变更或代码问题。先确认涉及的文件与模块，再按风险从高到低列出问题，" +
		"每条给出文件行号与修改建议；没有发现问题时明确说明检查过的范围。回答用中文，结论先行。"
)

// defaultWorkerIterations bounds one worker run. Workers are background
// agents, so the budget is lower than the interactive main agent's.
const defaultWorkerIterations = 12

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
func workerSubAgents(kind string, tools []einoTool.BaseTool) []agent.SubAgent {
	switch kind {
	case router.KindReview:
		return []agent.SubAgent{{
			Name:          "diff_scout",
			Description:   "确认变更涉及的文件、模块与影响范围（只读）",
			Instruction:   diffScoutInstruction,
			MaxIterations: 6,
			Tools:         tools,
		}}
	default:
		return []agent.SubAgent{{
			Name:          "code_locator",
			Description:   "定位与问题相关的文件、函数和调用链（只读）",
			Instruction:   locatorInstruction,
			MaxIterations: 6,
			Tools:         tools,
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
) (http.Handler, func(), error) {
	ctx := context.Background()

	reproRunner, err := buildWorkerRunner(ctx, chatModel, router.KindRepro, reproWorkerInstruction, workerTools, logger)
	if err != nil {
		return nil, nil, fmt.Errorf("build repro worker: %w", err)
	}
	reviewRunner, err := buildWorkerRunner(ctx, chatModel, router.KindReview, reviewWorkerInstruction, workerTools, logger)
	if err != nil {
		return nil, nil, fmt.Errorf("build review worker: %w", err)
	}
	runners := worker.Registry{
		router.KindRepro:  reproRunner,
		router.KindReview: reviewRunner,
	}

	shared := router.NewSharedContext()

	// The pool's result sink and the router reference each other: results need
	// the router to reach the shared context, and the router needs the pool to
	// dispatch. Binding the router through a variable keeps the cycle local and
	// safe, because Sink only fires after a task has been dispatched (by which
	// time the router exists).
	var rt *router.Router
	pool := worker.New(worker.PoolOptions{
		Runners:     runners,
		MaxParallel: cfg.MaxParallel,
		MaxAttempts: cfg.MaxAttempts,
		Sink: func(result worker.Result) {
			if rt == nil {
				return
			}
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
		},
		Logger: logger,
	})

	var notifier router.Notifier
	if cfg.NotifyURL != "" {
		notifier = newHTTPNotifier(cfg.NotifyURL)
	}

	rt = router.New(router.RouterOptions{
		Channels: []router.Channel{
			&router.IMChannel{Secret: cfg.IMSecret},
			&router.GitHubChannel{Secret: cfg.GitHubSecret},
			&router.EmailChannel{Secret: cfg.EmailSecret},
		},
		Context:    shared,
		Dispatcher: &poolDispatcher{pool: pool},
		Notifier:   notifier,
		Logger:     logger,
	})

	logger.Info("event router assembled",
		"kinds", []string{router.KindRepro, router.KindReview},
		"max_parallel", cfg.MaxParallel,
		"max_attempts", cfg.MaxAttempts,
		"im_enabled", cfg.IMSecret != "",
		"github_enabled", cfg.GitHubSecret != "",
		"email_enabled", cfg.EmailSecret != "",
		"notify", cfg.NotifyURL != "",
	)

	return rt.Handler(), pool.Close, nil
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
	kind string,
	instruction string,
	tools []einoTool.BaseTool,
	logger *slog.Logger,
) (worker.Runner, error) {
	subAgents := workerSubAgents(kind, tools)
	workerAgent, err := agent.NewWithSubAgentsAndOptions(ctx, chatModel, instruction, defaultWorkerIterations, tools, agent.Options{
		SubAgentInstruction: workerSubAgentGuidance(subAgents),
	}, subAgents...)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(subAgents))
	for _, sub := range subAgents {
		names = append(names, sub.Name)
	}
	logger.Info("worker runner built", "kind", kind, "tools", len(tools), "sub_agents", names)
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
