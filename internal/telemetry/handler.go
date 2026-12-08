package telemetry

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"eino-agent/internal/store"
)

type callStateKey struct{}
type agentNameKey struct{}

// callState carries one callback's span between its start and end timing.
type callState struct {
	kind    string
	span    trace.Span
	started time.Time
	agent   string
	model   string
	tool    string
	ended   bool
}

func stateFrom(ctx context.Context) *callState {
	state, _ := ctx.Value(callStateKey{}).(*callState)
	return state
}

// newCallbackHandler builds the single handler that turns Eino agent, model and
// tool callbacks into spans and model-call records.
func newCallbackHandler(turn *Turn) callbacks.Handler {
	return callbacks.NewHandlerBuilder().
		OnStartFn(turn.onStart).
		OnEndFn(turn.onEnd).
		OnErrorFn(turn.onError).
		OnStartWithStreamInputFn(turn.onStartWithStreamInput).
		OnEndWithStreamOutputFn(turn.onEndWithStreamOutput).
		Build()
}

func (t *Turn) onStart(ctx context.Context, info *callbacks.RunInfo, input callbacks.CallbackInput) context.Context {
	if t == nil {
		return ctx
	}
	switch componentOf(info) {
	case components.ComponentOfChatModel:
		in := model.ConvCallbackInput(input)
		name := t.recorder.cfg.ModelName
		if in.Config != nil && strings.TrimSpace(in.Config.Model) != "" {
			name = strings.TrimSpace(in.Config.Model)
		}
		if name == "" {
			name = "unknown"
		}
		agent := modelAgentName(ctx, info)
		ctx, span := t.recorder.tracer.Start(ctx, "model.call", trace.WithAttributes(
			attribute.String(attrTurnID, t.turnID),
			attribute.String(attrSessionID, t.sessionID),
			attribute.String(attrAgent, agent),
			attribute.String(attrModel, name),
		))
		return context.WithValue(ctx, callStateKey{}, &callState{
			kind: "model", span: span, started: t.recorder.now(), agent: agent, model: name,
		})

	case components.ComponentOfTool:
		name := "unknown"
		if info != nil && strings.TrimSpace(info.Name) != "" {
			name = strings.TrimSpace(info.Name)
		}
		agent := agentNameOf(ctx)
		ctx, span := t.recorder.tracer.Start(ctx, "tool."+name, trace.WithAttributes(
			attribute.String(attrTurnID, t.turnID),
			attribute.String(attrSessionID, t.sessionID),
			attribute.String(attrAgent, agent),
			attribute.String(attrTool, name),
		))
		return context.WithValue(ctx, callStateKey{}, &callState{
			kind: "tool", span: span, started: t.recorder.now(), agent: agent, tool: name,
		})

	case adk.ComponentOfAgent:
		name := "agent"
		if info != nil && strings.TrimSpace(info.Name) != "" {
			name = strings.TrimSpace(info.Name)
		}
		// The agent name flows to model and tool callbacks below this run.
		ctx = context.WithValue(ctx, agentNameKey{}, name)
		ctx, span := t.recorder.tracer.Start(ctx, "agent."+name, trace.WithAttributes(
			attribute.String(attrTurnID, t.turnID),
			attribute.String(attrSessionID, t.sessionID),
			attribute.String(attrAgent, name),
		))
		return context.WithValue(ctx, callStateKey{}, &callState{
			kind: "agent", span: span, started: t.recorder.now(), agent: name,
		})
	}
	return ctx
}

func (t *Turn) onEnd(ctx context.Context, info *callbacks.RunInfo, output callbacks.CallbackOutput) context.Context {
	state := stateFrom(ctx)
	if t == nil || state == nil || !state.matches(info) {
		return ctx
	}
	switch state.kind {
	case "model":
		usage, _ := usageFromOutput(output)
		t.finishModelCall(state, usage, nil)
	case "tool":
		t.finishSpan(state, nil)
	case "agent":
		drainAgentEvents(output)
		t.finishSpan(state, nil)
	}
	return ctx
}

func (t *Turn) onError(ctx context.Context, info *callbacks.RunInfo, err error) context.Context {
	state := stateFrom(ctx)
	if t == nil || state == nil || !state.matches(info) {
		return ctx
	}
	if state.kind == "model" {
		t.finishModelCall(state, Usage{}, err)
		return ctx
	}
	t.finishSpan(state, err)
	return ctx
}

// onStartWithStreamInput only has to close the private copy; the app feeds
// complete messages into the agent, so no component starts with a stream input.
func (t *Turn) onStartWithStreamInput(ctx context.Context, _ *callbacks.RunInfo, input *schema.StreamReader[callbacks.CallbackInput]) context.Context {
	if input != nil {
		input.Close()
	}
	return ctx
}

// onEndWithStreamOutput closes a streaming model call, taking usage from the
// final chunk (the OpenAI-compatible models send it as an empty last message).
func (t *Turn) onEndWithStreamOutput(ctx context.Context, info *callbacks.RunInfo, output *schema.StreamReader[callbacks.CallbackOutput]) context.Context {
	state := stateFrom(ctx)
	if output != nil {
		defer output.Close()
	}
	if t == nil || state == nil || output == nil || !state.matches(info) {
		return ctx
	}
	if state.kind != "model" {
		for {
			if _, err := output.Recv(); err != nil {
				break
			}
		}
		t.finishSpan(state, nil)
		return ctx
	}

	var usage Usage
	for {
		out, err := output.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.finishModelCall(state, Usage{}, err)
			return ctx
		}
		if parsed, ok := usageFromOutput(out); ok {
			usage = parsed
		}
	}
	t.finishModelCall(state, usage, nil)
	return ctx
}

func (t *Turn) finishModelCall(state *callState, usage Usage, runErr error) {
	if state.ended {
		return
	}
	state.ended = true
	status := "ok"
	message := ""
	if runErr != nil {
		status = "error"
		message = truncateError(runErr.Error())
	}
	call := store.ModelCall{
		ID:               uuid.NewString(),
		TraceID:          t.traceID,
		TurnID:           t.turnID,
		SessionID:        t.sessionID,
		Agent:            state.agent,
		Model:            state.model,
		PromptTokens:     usage.Prompt,
		CachedTokens:     usage.Cached,
		CompletionTokens: usage.Completion,
		TotalTokens:      usage.Total,
		Status:           status,
		ErrorMessage:     message,
		StartedAt:        state.started.UTC(),
		DurationMS:       durationMillis(state.started, t.recorder.now()),
	}
	attrs := []attribute.KeyValue{
		attribute.Int("eino.prompt_tokens", usage.Prompt),
		attribute.Int("eino.cached_tokens", usage.Cached),
		attribute.Int("eino.completion_tokens", usage.Completion),
		attribute.Int("eino.total_tokens", usage.Total),
	}
	if status == "ok" {
		if micros, priced := t.recorder.cfg.Prices.Cost(state.model, usage); priced {
			call.CostMicros = &micros
			call.Currency = t.recorder.cfg.Prices.Currency()
			call.PriceVersion = t.recorder.cfg.Prices.Version()
			attrs = append(attrs,
				attribute.Int64("eino.cost_micros", micros),
				attribute.String("eino.currency", call.Currency),
			)
		}
	}
	t.endSpan(state, status, message, attrs)
	t.recordCall(call)
}

func (t *Turn) finishSpan(state *callState, runErr error) {
	if state.ended {
		return
	}
	state.ended = true
	status := "ok"
	message := ""
	if runErr != nil {
		status = "error"
		message = truncateError(runErr.Error())
	}
	t.endSpan(state, status, message, nil)
}

func (t *Turn) endSpan(state *callState, status, message string, attrs []attribute.KeyValue) {
	state.span.SetAttributes(attrs...)
	state.span.SetAttributes(attribute.String(attrStatus, status))
	if message != "" {
		state.span.SetAttributes(attribute.String(attrError, message))
		state.span.SetStatus(codes.Error, message)
	}
	state.span.End()
}

// usageFromOutput reads usage either from the component callback or from the
// message metadata, depending on where the callback was injected.
func usageFromOutput(output callbacks.CallbackOutput) (Usage, bool) {
	out := model.ConvCallbackOutput(output)
	if out == nil {
		return Usage{}, false
	}
	if out.TokenUsage != nil {
		return Usage{
			Prompt:     out.TokenUsage.PromptTokens,
			Cached:     out.TokenUsage.PromptTokenDetails.CachedTokens,
			Completion: out.TokenUsage.CompletionTokens,
			Total:      out.TokenUsage.TotalTokens,
		}, true
	}
	if out.Message != nil && out.Message.ResponseMeta != nil && out.Message.ResponseMeta.Usage != nil {
		usage := out.Message.ResponseMeta.Usage
		return Usage{
			Prompt:     usage.PromptTokens,
			Cached:     usage.PromptTokenDetails.CachedTokens,
			Completion: usage.CompletionTokens,
			Total:      usage.TotalTokens,
		}, true
	}
	return Usage{}, false
}

// componentOf returns the callback's component so only real models, tools and
// agents open spans. Graph lambdas also pass []*schema.Message, so the input
// type alone is not enough to identify a model call.
func componentOf(info *callbacks.RunInfo) components.Component {
	if info == nil {
		return ""
	}
	return info.Component
}

func (s *callState) matches(info *callbacks.RunInfo) bool {
	switch s.kind {
	case "model":
		return componentOf(info) == components.ComponentOfChatModel
	case "tool":
		return componentOf(info) == components.ComponentOfTool
	case "agent":
		return componentOf(info) == adk.ComponentOfAgent
	default:
		return false
	}
}

func agentNameOf(ctx context.Context) string {
	name, _ := ctx.Value(agentNameKey{}).(string)
	return strings.TrimSpace(name)
}

func modelAgentName(ctx context.Context, info *callbacks.RunInfo) string {
	if name := agentNameOf(ctx); name != "" {
		return name
	}
	if info != nil {
		return strings.TrimSpace(info.Name)
	}
	return ""
}

// drainAgentEvents consumes the per-handler copy of an agent's event stream.
// Leaving it unread would keep the copying goroutine and its buffer alive.
func drainAgentEvents(output callbacks.CallbackOutput) {
	out := adk.ConvAgentCallbackOutput(output)
	if out == nil || out.Events == nil {
		return
	}
	go func() {
		for {
			if _, ok := out.Events.Next(); !ok {
				return
			}
		}
	}()
}

func durationMillis(start, end time.Time) int64 {
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}
