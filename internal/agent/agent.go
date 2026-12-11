package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/telemetry"
	worktool "eino-agent/internal/tool"
)

// Agent runs the P1 main ChatModelAgent and returns complete or streamed responses.
type Agent struct {
	runner       *adk.Runner
	streamRunner *adk.Runner
	approvals    ApprovalStore
}

// Options configures resumable approval support for an agent.
type Options struct {
	CheckPointStore adk.CheckPointStore
	ApprovalStore   ApprovalStore
	// ModelRetry and ModelFailover come from ModelRetryConfig and
	// ModelFailoverConfig; nil leaves that layer off.
	ModelRetry    *adk.ModelRetryConfig
	ModelFailover *adk.ModelFailoverConfig[*schema.Message]
	// SubAgentInstruction overrides the guidance appended when sub-agents are
	// present. The built-in text names this service's three interactive
	// sub-agents, so a caller that brings its own (the background workers) must
	// supply guidance that matches its actual toolset instead of inheriting
	// routing advice for tools it does not have.
	SubAgentInstruction string
}

// ErrInterrupted reports that the run stopped for a user approval decision.
var ErrInterrupted = errors.New("agent run interrupted for approval")

// SubAgent describes a child agent exposed to the main agent as a tool.
type SubAgent struct {
	Name          string
	Description   string
	Instruction   string
	MaxIterations int
	Tools         []einoTool.BaseTool
}

const mainAgentName = "compose"

// adkIterationCeiling keeps ADK's own counter out of the way: ADK persists
// RemainingIterations in the checkpoint, so a resumed run would inherit a
// shrunken budget. ForceAnswer enforces the configured per-run hard limit, so
// every run and resume gets its own full window.
const adkIterationCeiling = 1 << 30

const readToolInstruction = "\n\n你可以使用 project_scan、project_search、read_files 查看工作区代码。" +
	"路径必须位于工作区内；先扫描再读取，引用代码时给出相对路径和行号。"

const terminalInstruction = "\n\n你可以使用 terminal_exec 在工作区内执行 shell 命令，用于运行测试或查看 git 状态。" +
	"当用户明确要求执行破坏性命令时，直接调用 terminal_exec，不要自行拒绝或改用更弱的命令；" +
	"运行时会暂停该调用并把决定交给用户审批，批准后才执行，拒绝则不执行。"

const subAgentInstruction = "\n\n可用子 Agent：repo_analyzer（整体分析仓库并输出结构化报告）、project_qa（基于仓库代码回答具体模块、函数或流程的追问）、db_report（查询本服务数据库并生成数据报表）。" +
	"当用户要求整体分析、理解或介绍当前仓库时，必须调用 repo_analyzer；" +
	"当用户基于当前仓库追问具体实现、模块、函数或流程时，调用 project_qa；" +
	"当用户要求数据统计、用量/成本分析或数据库报表时，必须调用 db_report；" +
	"简单问题或单个只读工具能解决时可以直接处理。不要用零散工具调用替代整体仓库分析。" +
	"子 Agent 的最终回答会直接返回给用户。"

// subAgentGuidance picks the paragraph appended when sub-agents are present: a
// caller-supplied override wins, otherwise the built-in routing advice for this
// service's interactive sub-agents applies.
func subAgentGuidance(override string) string {
	if strings.TrimSpace(override) != "" {
		return override
	}
	return subAgentInstruction
}

// New builds the main agent around an injected chat model. Tests supply a fake
// model; production supplies the DeepSeek-backed OpenAI-compatible model.
func New(ctx context.Context, chatModel model.BaseModel[*schema.Message], instruction string, maxIterations int, tools ...einoTool.BaseTool) (*Agent, error) {
	return NewWithSubAgents(ctx, chatModel, instruction, maxIterations, tools)
}

// NewWithSubAgents builds the main agent and exposes each sub-agent as an
// AgentTool. Sub-agent final text is returned directly to the caller.
func NewWithSubAgents(ctx context.Context, chatModel model.BaseModel[*schema.Message], instruction string, maxIterations int, tools []einoTool.BaseTool, subAgents ...SubAgent) (*Agent, error) {
	return NewWithSubAgentsAndOptions(ctx, chatModel, instruction, maxIterations, tools, Options{}, subAgents...)
}

// NewWithSubAgentsAndOptions builds the main agent with optional persistent
// checkpoints and terminal approval interrupts.
func NewWithSubAgentsAndOptions(ctx context.Context, chatModel model.BaseModel[*schema.Message], instruction string, maxIterations int, tools []einoTool.BaseTool, options Options, subAgents ...SubAgent) (*Agent, error) {
	if chatModel == nil {
		return nil, errors.New("chat model is required")
	}
	if maxIterations <= 0 {
		return nil, errors.New("max iterations must be positive")
	}
	if (options.CheckPointStore == nil) != (options.ApprovalStore == nil) {
		return nil, errors.New("checkpoint and approval stores must be configured together")
	}

	allTools := append([]einoTool.BaseTool(nil), tools...)
	returnDirectly := make(map[string]bool, len(subAgents))
	for _, sub := range subAgents {
		if err := validateSubAgent(sub); err != nil {
			return nil, err
		}
		childInstruction := strings.TrimSpace(sub.Instruction)
		// Only sub-agents carrying the workspace read tools get the workspace
		// instruction; db_report has its own DB-only toolset.
		if hasAnyToolNamed(ctx, sub.Tools, "project_scan", "project_search", "read_files") {
			childInstruction += readToolInstruction
		}
		childConfig := &adk.ChatModelAgentConfig{
			Name:                sub.Name,
			Description:         sub.Description,
			Instruction:         childInstruction,
			Model:               chatModel,
			MaxIterations:       adkIterationCeiling,
			Handlers:            []adk.ChatModelAgentMiddleware{newForceAnswerMiddleware(sub.MaxIterations)},
			ModelRetryConfig:    options.ModelRetry,
			ModelFailoverConfig: options.ModelFailover,
		}
		if len(sub.Tools) > 0 {
			childConfig.ToolsConfig = adk.ToolsConfig{
				ToolsNodeConfig: compose.ToolsNodeConfig{Tools: sub.Tools, ExecuteSequentially: true},
			}
		}
		child, err := adk.NewChatModelAgent(ctx, childConfig)
		if err != nil {
			return nil, fmt.Errorf("build sub-agent %s: %w", sub.Name, err)
		}
		agentTool := adk.NewAgentTool(ctx, child)
		allTools = append(allTools, agentTool)
		returnDirectly[sub.Name] = true
	}

	if len(tools) > 0 {
		instruction = strings.TrimSpace(instruction) + readToolInstruction
	}
	if hasToolNamed(ctx, tools, "terminal_exec") {
		instruction = strings.TrimSpace(instruction) + terminalInstruction
	}
	if len(subAgents) > 0 {
		instruction = strings.TrimSpace(instruction) + subAgentGuidance(options.SubAgentInstruction)
	}

	config := &adk.ChatModelAgentConfig{
		Name:                mainAgentName,
		Description:         "代码学习与项目分析助手",
		Instruction:         instruction,
		Model:               chatModel,
		MaxIterations:       adkIterationCeiling,
		Handlers:            []adk.ChatModelAgentMiddleware{newForceAnswerMiddleware(maxIterations)},
		ModelRetryConfig:    options.ModelRetry,
		ModelFailoverConfig: options.ModelFailover,
	}
	if len(allTools) > 0 {
		toolsConfig := compose.ToolsNodeConfig{Tools: allTools, ExecuteSequentially: true}
		if options.ApprovalStore != nil && hasToolNamed(ctx, tools, "terminal_exec") {
			toolsConfig.ToolCallMiddlewares = []compose.ToolMiddleware{ApprovalMiddleware(options.ApprovalStore)}
		}
		config.ToolsConfig = adk.ToolsConfig{
			// ponytail: serial execution keeps tool events ordered and the sink lock-free.
			ToolsNodeConfig:    toolsConfig,
			ReturnDirectly:     returnDirectly,
			EmitInternalEvents: len(subAgents) > 0,
		}
	}

	mainAgent, err := adk.NewChatModelAgent(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("build main agent: %w", err)
	}

	return &Agent{
		runner:       adk.NewRunner(ctx, adk.RunnerConfig{Agent: mainAgent, CheckPointStore: options.CheckPointStore}),
		streamRunner: adk.NewRunner(ctx, adk.RunnerConfig{Agent: mainAgent, EnableStreaming: true, CheckPointStore: options.CheckPointStore}),
		approvals:    options.ApprovalStore,
	}, nil
}

func hasToolNamed(ctx context.Context, tools []einoTool.BaseTool, name string) bool {
	return hasAnyToolNamed(ctx, tools, name)
}

func hasAnyToolNamed(ctx context.Context, tools []einoTool.BaseTool, names ...string) bool {
	for _, base := range tools {
		info, err := base.Info(ctx)
		if err != nil || info == nil {
			continue
		}
		for _, name := range names {
			if info.Name == name {
				return true
			}
		}
	}
	return false
}

func validateSubAgent(sub SubAgent) error {
	if strings.TrimSpace(sub.Name) == "" {
		return errors.New("sub-agent name is required")
	}
	if strings.TrimSpace(sub.Description) == "" {
		return fmt.Errorf("sub-agent %s description is required", sub.Name)
	}
	if strings.TrimSpace(sub.Instruction) == "" {
		return fmt.Errorf("sub-agent %s instruction is required", sub.Name)
	}
	if sub.MaxIterations <= 0 {
		return fmt.Errorf("sub-agent %s max iterations must be positive", sub.Name)
	}
	return nil
}

// Chat sends one turn to the agent and returns the final assistant text.
func (a *Agent) Chat(ctx context.Context, input string) (string, error) {
	return a.ChatWithHistory(ctx, nil, input)
}

// ChatWithHistory sends prior user/assistant messages plus the current turn.
func (a *Agent) ChatWithHistory(ctx context.Context, history []*schema.Message, input string) (string, error) {
	if strings.TrimSpace(input) == "" {
		return "", errors.New("input is required")
	}

	reply, err := a.consumeEvents(ctx, a.runner.Run(ctx, withUserMessage(history, input), runOptions(ctx)...))
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(reply) == "" {
		return "", errors.New("agent returned an empty response")
	}
	return reply, nil
}

// Stream sends one turn to the agent and forwards assistant text and tool
// events as they arrive. The callback is synchronous: a write failure stops the
// run.
func (a *Agent) Stream(ctx context.Context, input string, onEvent func(worktool.Event) error) error {
	return a.StreamWithHistory(ctx, nil, input, onEvent)
}

// StreamWithHistory is Stream with prior user/assistant messages.
func (a *Agent) StreamWithHistory(ctx context.Context, history []*schema.Message, input string, onEvent func(worktool.Event) error) error {
	if strings.TrimSpace(input) == "" {
		return errors.New("input is required")
	}
	if onEvent == nil {
		return errors.New("event callback is required")
	}
	if a.streamRunner == nil {
		return errors.New("stream runner is not configured")
	}
	ctx = worktool.WithEmitter(ctx, onEvent)
	return a.consumeStream(ctx, a.streamRunner.Run(ctx, withUserMessage(history, input), runOptions(ctx)...), onEvent)
}

// ResumeStream continues an interrupted run from its persisted checkpoint.
func (a *Agent) ResumeStream(ctx context.Context, checkpointID, interruptID string, decision worktool.ApprovalDecision, onEvent func(worktool.Event) error) error {
	if onEvent == nil {
		return errors.New("event callback is required")
	}
	if a.streamRunner == nil {
		return errors.New("stream runner is not configured")
	}
	checkpointID = strings.TrimSpace(checkpointID)
	interruptID = strings.TrimSpace(interruptID)
	if checkpointID == "" || interruptID == "" {
		return errors.New("checkpoint and interrupt ids are required")
	}
	ctx = worktool.WithEmitter(ctx, onEvent)
	iterator, err := a.streamRunner.ResumeWithParams(ctx, checkpointID, &adk.ResumeParams{
		Targets: map[string]any{interruptID: approvalDecision{
			Decision: decision.Decision,
			Comment:  decision.Comment,
		}},
	}, callbackOptions(ctx)...)
	if err != nil {
		return fmt.Errorf("resume agent: %w", err)
	}
	return a.consumeStream(ctx, iterator, onEvent)
}

func (a *Agent) consumeStream(ctx context.Context, iterator *adk.AsyncIterator[*adk.AgentEvent], onEvent func(worktool.Event) error) error {
	streamed := make(map[string]bool)
	seenCalls := make(map[string]bool)
	for {
		event, ok := iterator.Next()
		if !ok {
			break
		}
		if event == nil {
			continue
		}
		if event.Err != nil {
			return fmt.Errorf("agent run: %w", event.Err)
		}
		if event.Action != nil && event.Action.Interrupted != nil {
			if err := a.handleInterrupt(ctx, event.Action.Interrupted); err != nil {
				return err
			}
			return ErrInterrupted
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}

		output := event.Output.MessageOutput
		if output.IsStreaming {
			if output.MessageStream == nil {
				continue
			}
			err := streamDeltas(ctx, output.MessageStream, func(chunk *schema.Message) error {
				return observeSubAgentCalls(event.AgentName, chunk.ToolCalls, seenCalls, onEvent)
			}, func(text string) error {
				if text == "" {
					return nil
				}
				streamed[event.AgentName] = true
				return onEvent(worktool.Event{Kind: worktool.EventDelta, Content: text})
			})
			if err != nil {
				return err
			}
			continue
		}
		if output.Message == nil {
			continue
		}
		if err := observeSubAgentCalls(event.AgentName, output.Message.ToolCalls, seenCalls, onEvent); err != nil {
			return err
		}
		// A non-streaming final message is the whole reply. If that agent
		// already streamed chunks, forwarding it again would duplicate text.
		if streamed[event.AgentName] || output.Message.Role != schema.Assistant {
			continue
		}
		if output.Message.Content == "" {
			continue
		}
		streamed[event.AgentName] = true
		if err := onEvent(worktool.Event{Kind: worktool.EventDelta, Content: output.Message.Content}); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func runOptions(ctx context.Context) []adk.AgentRunOption {
	var options []adk.AgentRunOption
	if metadata, ok := worktool.RunMetadataFrom(ctx); ok && strings.TrimSpace(metadata.CheckpointID) != "" {
		options = append(options, adk.WithCheckPointID(metadata.CheckpointID))
	}
	return append(options, callbackOptions(ctx)...)
}

// callbackOptions injects telemetry callbacks; resumes reuse the same path so
// the second half of an interrupted turn is traced too.
func callbackOptions(ctx context.Context) []adk.AgentRunOption {
	if handlers := telemetry.CallbacksFrom(ctx); len(handlers) > 0 {
		return []adk.AgentRunOption{adk.WithCallbacks(handlers...)}
	}
	return nil
}

func (a *Agent) handleInterrupt(ctx context.Context, info *adk.InterruptInfo) error {
	if info == nil {
		return errors.New("approval interrupt is missing")
	}
	var root *adk.InterruptCtx
	roots := 0
	for _, candidate := range info.InterruptContexts {
		if candidate != nil && candidate.IsRootCause {
			root = candidate
			roots++
		}
	}
	if root == nil {
		return errors.New("approval interrupt has no root cause")
	}
	if roots > 1 {
		return errors.New("multiple root-cause interrupts are not supported")
	}
	approval, ok := approvalInfoOf(root.Info)
	if !ok {
		return errors.New("approval interrupt info is invalid")
	}
	if a.approvals != nil {
		if err := a.approvals.SetApprovalInterrupt(ctx, approval.ApprovalID, root.ID); err != nil {
			return fmt.Errorf("record approval interrupt: %w", err)
		}
	}
	return worktool.Emit(ctx, worktool.Event{
		Kind:         worktool.EventInterrupt,
		ApprovalID:   approval.ApprovalID,
		CheckpointID: approval.CheckpointID,
		InterruptID:  root.ID,
		Name:         approval.ToolName,
		Arguments:    approval.Arguments,
		Reason:       approval.Reason,
	})
}

func approvalInfoOf(value any) (approvalInfo, bool) {
	switch typed := value.(type) {
	case approvalInfo:
		return typed, true
	case *approvalInfo:
		if typed != nil {
			return *typed, true
		}
	}
	return approvalInfo{}, false
}

func streamDeltas(ctx context.Context, stream *schema.StreamReader[*schema.Message], onChunk func(*schema.Message) error, onDelta func(string) error) error {
	defer stream.Close()
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read model stream: %w", err)
		}
		if chunk == nil {
			continue
		}
		if onChunk != nil {
			if err := onChunk(chunk); err != nil {
				return err
			}
		}
		if chunk.Content != "" {
			if err := onDelta(chunk.Content); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// observeSubAgentCalls turns a sub-agent's model tool calls into observe
// events, deduplicated because streaming providers repeat the call metadata.
func observeSubAgentCalls(agentName string, calls []schema.ToolCall, seen map[string]bool, onEvent func(worktool.Event) error) error {
	if agentName == "" || agentName == mainAgentName {
		return nil
	}
	for _, call := range calls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			continue
		}
		idKey := ""
		if call.ID != "" {
			idKey = "id:" + call.ID
		}
		nameKey := "name:" + name
		if (idKey != "" && seen[idKey]) || seen[nameKey] {
			continue
		}
		seen[nameKey] = true
		if idKey != "" {
			seen[idKey] = true
		}
		if err := onEvent(worktool.Event{
			Kind:      worktool.EventObserve,
			AgentName: agentName,
			Content:   "调用工具 " + name,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) consumeEvents(ctx context.Context, iterator *adk.AsyncIterator[*adk.AgentEvent]) (string, error) {
	var reply string
	for {
		event, ok := iterator.Next()
		if !ok {
			break
		}
		if event == nil {
			continue
		}
		if event.Action != nil && event.Action.Interrupted != nil {
			if err := a.handleInterrupt(ctx, event.Action.Interrupted); err != nil {
				return "", err
			}
			return "", ErrInterrupted
		}
		text, err := eventReply(event)
		if err != nil {
			return "", err
		}
		if text != "" {
			reply = text
		}
	}
	return reply, nil
}

func eventReply(event *adk.AgentEvent) (string, error) {
	if event == nil {
		return "", nil
	}
	if event.Err != nil {
		return "", fmt.Errorf("agent run: %w", event.Err)
	}
	if event.Output == nil || event.Output.MessageOutput == nil {
		return "", nil
	}

	output := event.Output.MessageOutput
	if output.IsStreaming {
		if output.MessageStream == nil {
			return "", nil
		}
		return drainStream(output.MessageStream)
	}
	if output.Message == nil || output.Message.Role != schema.Assistant {
		return "", nil
	}
	return output.Message.Content, nil
}

func drainStream(stream *schema.StreamReader[*schema.Message]) (string, error) {
	defer stream.Close()
	var builder strings.Builder
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read model stream: %w", err)
		}
		if chunk != nil {
			builder.WriteString(chunk.Content)
		}
	}
	return builder.String(), nil
}

func withUserMessage(history []*schema.Message, input string) []*schema.Message {
	messages := make([]*schema.Message, 0, len(history)+1)
	for _, message := range history {
		if message != nil {
			messages = append(messages, message)
		}
	}
	return append(messages, schema.UserMessage(input))
}
