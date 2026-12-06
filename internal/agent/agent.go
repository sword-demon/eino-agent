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

// Agent runs the P1 main ChatModelAgent and returns complete or streamed responses.
type Agent struct {
	runner       *adk.Runner
	streamRunner *adk.Runner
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

	return &Agent{
		runner:       adk.NewRunner(ctx, adk.RunnerConfig{Agent: mainAgent}),
		streamRunner: adk.NewRunner(ctx, adk.RunnerConfig{Agent: mainAgent, EnableStreaming: true}),
	}, nil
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

// Stream sends one turn to the agent and forwards assistant text chunks as
// they arrive. The callback is synchronous: a write failure stops the run.
func (a *Agent) Stream(ctx context.Context, input string, onDelta func(string) error) error {
	if strings.TrimSpace(input) == "" {
		return errors.New("input is required")
	}
	if onDelta == nil {
		return errors.New("delta callback is required")
	}
	if a.streamRunner == nil {
		return errors.New("stream runner is not configured")
	}

	emitted := false
	iterator := a.streamRunner.Query(ctx, input)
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
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}

		output := event.Output.MessageOutput
		if output.IsStreaming {
			if output.MessageStream == nil {
				continue
			}
			err := streamDeltas(ctx, output.MessageStream, func(text string) error {
				if text == "" {
					return nil
				}
				emitted = true
				return onDelta(text)
			})
			if err != nil {
				return err
			}
			continue
		}
		// A non-streaming final message is the whole reply. If the model
		// already streamed chunks, forwarding it again would duplicate text.
		if emitted || output.Message == nil || output.Message.Role != schema.Assistant {
			continue
		}
		if output.Message.Content == "" {
			continue
		}
		emitted = true
		if err := onDelta(output.Message.Content); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func streamDeltas(ctx context.Context, stream *schema.StreamReader[*schema.Message], onDelta func(string) error) error {
	defer stream.Close()
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read model stream: %w", err)
		}
		if chunk == nil || chunk.Content == "" {
			continue
		}
		if err := onDelta(chunk.Content); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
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
