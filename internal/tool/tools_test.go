package tool

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

type panicTool struct{}

func (panicTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "panic_tool"}, nil
}

func (panicTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	panic("password=supersecret")
}

func TestObservedToolEmitsCallAndRecoversPanic(t *testing.T) {
	var events []Event
	ctx := WithEmitter(context.Background(), func(event Event) error {
		events = append(events, event)
		return nil
	})

	result, err := (observed{InvokableTool: panicTool{}, name: "panic_tool"}).InvokableRun(ctx, `{"path":"."}`)
	if err != nil {
		t.Fatalf("panic must become a tool result, got error: %v", err)
	}
	if len(events) != 2 || events[0].Kind != EventToolCall || events[1].Kind != EventToolResult {
		t.Fatalf("events = %+v, want tool_call then tool_result", events)
	}
	if events[1].Code != 500 || !strings.Contains(events[1].Error, "panicked") {
		t.Fatalf("tool_result = %+v", events[1])
	}
	if strings.Contains(result, "supersecret") || strings.Contains(events[1].Error, "supersecret") {
		t.Fatalf("panic message leaked a secret: %q / %q", result, events[1].Error)
	}
}

func TestObservedToolPropagatesEmitterErrors(t *testing.T) {
	calls := 0
	ctx := WithEmitter(context.Background(), func(Event) error {
		calls++
		if calls == 2 {
			return errors.New("emit failed")
		}
		return nil
	})

	_, err := (observed{InvokableTool: panicTool{}, name: "panic_tool"}).InvokableRun(ctx, `{}`)
	if err == nil || err.Error() != "emit failed" {
		t.Fatalf("emitter error = %v, want emit failed", err)
	}
}
