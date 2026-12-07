package agent

import (
	"context"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

const forceAnswerInstruction = "已达到本轮工具调用上限。不要继续调用工具，请基于已经获得的信息直接回答用户。"

// forceAnswerState is per run: BeforeAgent creates a fresh one, so a resumed
// run starts counting from zero.
type forceAnswerState struct {
	toolCallRounds int
	forced         bool
}

type forceAnswerStateKey struct{}

// forceAnswerMiddleware reserves the last allowed model call for a direct
// answer. The ADK MaxIterations is configured one higher, so the reserved call
// happens instead of failing with ErrExceedMaxIterations.
type forceAnswerMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
	maxIterations int
}

func newForceAnswerMiddleware(maxIterations int) *forceAnswerMiddleware {
	return &forceAnswerMiddleware{
		BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{},
		maxIterations:                maxIterations,
	}
}

func (m *forceAnswerMiddleware) BeforeAgent(ctx context.Context, runCtx *adk.ChatModelAgentContext) (context.Context, *adk.ChatModelAgentContext, error) {
	return context.WithValue(ctx, forceAnswerStateKey{}, &forceAnswerState{}), runCtx, nil
}

func (m *forceAnswerMiddleware) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.TypedModelContext[*schema.Message]) (context.Context, *adk.ChatModelAgentState, error) {
	if len(state.Messages) > 0 && len(state.Messages[len(state.Messages)-1].ToolCalls) > 0 {
		forceAnswerStateFrom(ctx).toolCallRounds++
	}
	return ctx, state, nil
}

func (m *forceAnswerMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.TypedModelContext[*schema.Message]) (context.Context, *adk.ChatModelAgentState, error) {
	current := forceAnswerStateFrom(ctx)
	if current.toolCallRounds < m.maxIterations-1 {
		return ctx, state, nil
	}
	// The ADK wrapper refills nil ToolInfos from its config before every call,
	// so the forced call has to clear it each time.
	state.ToolInfos = nil
	if !current.forced {
		current.forced = true
		state.Messages = append(state.Messages, schema.SystemMessage(forceAnswerInstruction))
	}
	return ctx, state, nil
}

func forceAnswerStateFrom(ctx context.Context) *forceAnswerState {
	state, ok := ctx.Value(forceAnswerStateKey{}).(*forceAnswerState)
	if !ok {
		return &forceAnswerState{}
	}
	return state
}
