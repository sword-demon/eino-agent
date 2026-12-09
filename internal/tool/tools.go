package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
)

// EventKind identifies one observable step in an agent turn.
type EventKind string

const (
	EventDelta      EventKind = "delta"
	EventToolCall   EventKind = "tool_call"
	EventToolResult EventKind = "tool_result"
	EventObserve    EventKind = "observe"
	EventInterrupt  EventKind = "interrupt"
)

// Event is the transport-neutral event emitted by the agent and mapped to SSE.
type Event struct {
	Kind         EventKind
	AgentName    string
	Content      string
	CallID       string
	Name         string
	Arguments    string
	Result       string
	Error        string
	DurationMS   int64
	Truncated    bool
	Code         int
	ApprovalID   string
	CheckpointID string
	InterruptID  string
	Reason       string
}

// Emitter receives events synchronously. Returning an error stops the tool run.
type Emitter func(Event) error

type emitterKey struct{}

// WithEmitter attaches an event emitter to a run context.
func WithEmitter(ctx context.Context, emit Emitter) context.Context {
	if emit == nil {
		return ctx
	}
	return context.WithValue(ctx, emitterKey{}, emit)
}

func emitEvent(ctx context.Context, event Event) error {
	emit, ok := ctx.Value(emitterKey{}).(Emitter)
	if !ok || emit == nil {
		return nil
	}
	return emit(event)
}

// NewWorkspaceTools builds the three read-only tools for one workspace.
func NewWorkspaceTools(root string, limits Limits) ([]tool.BaseTool, error) {
	workspace, err := NewWorkspace(root, limits)
	if err != nil {
		return nil, err
	}

	scan, err := utils.InferTool(
		"project_scan",
		"扫描工作区目录，返回树状文本和文件/目录统计；自动跳过依赖、构建和版本控制目录。",
		workspace.scan,
	)
	if err != nil {
		return nil, fmt.Errorf("build project_scan: %w", err)
	}
	search, err := utils.InferTool(
		"project_search",
		"在工作区中按大小写不敏感的字面量搜索代码，返回 路径:行号: 内容；不解释正则表达式。",
		workspace.search,
	)
	if err != nil {
		return nil, fmt.Errorf("build project_search: %w", err)
	}
	read, err := utils.InferTool(
		"read_files",
		"读取工作区中的一个或多个文本文件，可按行号截取；二进制文件会被拒绝，敏感信息会被脱敏。",
		workspace.readFiles,
	)
	if err != nil {
		return nil, fmt.Errorf("build read_files: %w", err)
	}

	return []tool.BaseTool{
		observed{InvokableTool: scan, name: "project_scan"},
		observed{InvokableTool: search, name: "project_search"},
		observed{InvokableTool: read, name: "read_files"},
	}, nil
}

// observed wraps a tool so every invocation emits tool_call and tool_result
// events. Eino does not surface local tool results as AgentEvents, so this is
// the only accurate place to observe them.
type observed struct {
	tool.InvokableTool
	name         string
	sanitizeArgs func(string) string
}

func (o observed) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (result string, err error) {
	callID := compose.GetToolCallID(ctx)
	started := time.Now()
	arguments := argumentsInJSON
	if o.sanitizeArgs != nil {
		arguments = o.sanitizeArgs(arguments)
	}
	if emitErr := emitEvent(ctx, Event{
		Kind:      EventToolCall,
		CallID:    callID,
		Name:      o.name,
		Arguments: Redact(arguments),
	}); emitErr != nil {
		return "", emitErr
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			message := Redact(fmt.Sprintf("tool %s panicked: %v", o.name, recovered))
			result = encodeError(500, message)
			err = o.emitResult(ctx, callID, started, result, resultMeta{Error: message, Code: 500})
		}
	}()

	result, runErr := o.InvokableTool.InvokableRun(ctx, argumentsInJSON, opts...)
	if runErr != nil {
		if ctx.Err() != nil {
			return "", runErr
		}
		message := Redact(runErr.Error())
		result = encodeError(500, message)
		return result, o.emitResult(ctx, callID, started, result, resultMeta{Error: message, Code: 500})
	}

	var meta resultMeta
	if unmarshalErr := json.Unmarshal([]byte(result), &meta); unmarshalErr != nil {
		meta = resultMeta{}
	}
	return result, o.emitResult(ctx, callID, started, result, meta)
}

func (o observed) emitResult(ctx context.Context, callID string, started time.Time, result string, meta resultMeta) error {
	return emitEvent(ctx, Event{
		Kind:       EventToolResult,
		CallID:     callID,
		Name:       o.name,
		Result:     result,
		Error:      Redact(meta.Error),
		DurationMS: time.Since(started).Milliseconds(),
		Truncated:  meta.Truncated,
		Code:       meta.Code,
	})
}

type resultMeta struct {
	Truncated bool   `json:"truncated"`
	Error     string `json:"error"`
	Code      int    `json:"code"`
}

// EncodeError renders one error as the shared tool error envelope. Exported
// for tool adapters outside this package (MCP bridging) so every tool source
// degrades with the same JSON shape.
func EncodeError(code int, message string) string {
	return encodeError(code, message)
}

func encodeError(code int, message string) string {
	data, err := json.Marshal(struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}{Error: message, Code: code})
	if err != nil {
		return `{"error":"tool failed","code":500}`
	}
	return string(data)
}

// Ensure the compile-time error stays meaningful if Eino changes the interface.
var _ tool.InvokableTool = observed{}

// NewObserved wraps an invokable tool so every invocation emits tool_call and
// tool_result events under the given display name. It is the exported seam
// for tool sources outside this package (MCP bridging) that must share the
// same observation channel — the emitter lives on the context, so a second
// implementation would split the event stream.
func NewObserved(invokable tool.InvokableTool, name string) tool.InvokableTool {
	return observed{InvokableTool: invokable, name: name}
}
