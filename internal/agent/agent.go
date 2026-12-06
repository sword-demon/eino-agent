package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// Agent runs the P1 main ChatModelAgent and returns a complete response.
type Agent struct {
	runner *adk.Runner
}

const mainAgentName = "compose"

// New builds the main agent around an injected chat model. Tests supply a fake
// model; production supplies the DeepSeek-backed OpenAI-compatible model.
func New(ctx context.Context, chatModel model.BaseModel[*schema.Message], instruction string, maxIterations int) (*Agent, error) {
	if chatModel == nil {
		return nil, errors.New("chat model is required")
	}
	if maxIterations <= 0 {
		return nil, errors.New("max iterations must be positive")
	}

	mainAgent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          mainAgentName,
		Description:   "代码学习与项目分析助手",
		Instruction:   instruction,
		Model:         chatModel,
		MaxIterations: maxIterations,
	})
	if err != nil {
		return nil, fmt.Errorf("build main agent: %w", err)
	}

	return &Agent{runner: adk.NewRunner(ctx, adk.RunnerConfig{Agent: mainAgent})}, nil
}

// Chat sends one turn to the agent and returns the final assistant text.
func (a *Agent) Chat(ctx context.Context, input string) (string, error) {
	if strings.TrimSpace(input) == "" {
		return "", errors.New("input is required")
	}

	reply, err := consumeEvents(a.runner.Query(ctx, input))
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

func consumeEvents(iterator *adk.AsyncIterator[*adk.AgentEvent]) (string, error) {
	var reply string
	for {
		event, ok := iterator.Next()
		if !ok {
			break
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
