package mcp

import (
	"context"
	"fmt"

	einoTool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"eino-agent/internal/tool"
)

// mcpTool adapts one remote MCP tool to the Eino InvokableTool interface.
// Invocation forwards arguments verbatim; errors come back as error-text
// results, never as a Go error — a failing MCP tool must degrade the same way
// a failing built-in tool does (spec D4), with the Agent run continuing.
type mcpTool struct {
	invokable einoTool.InvokableTool // the officialmcp-generated tool doing the actual call
	prefixed  string                 // <server>_<tool>, computed once at construction
	server    string
	origName  string
	desc      string
}

func newMCPTool(invokable einoTool.InvokableTool, server, origName, desc string) *mcpTool {
	return &mcpTool{
		invokable: invokable,
		prefixed:  toolName(server, origName),
		server:    server,
		origName:  origName,
		desc:      desc,
	}
}

// toolName is the deterministic `<server>_<tool>` prefix. MCP tool names are
// not unique across servers (everyone has a "search"), so the server name is
// the namespace.
func toolName(server, orig string) string {
	return server + "_" + orig
}

// Info declares the bridged tool under its prefixed name, with a description
// header carrying the origin and the original tool name so the model knows
// where the tool came from. The parameter schema is the remote tool's
// contract and is forwarded unchanged.
func (t *mcpTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	inner, err := t.invokable.Info(ctx)
	if err != nil {
		return nil, err
	}
	return &schema.ToolInfo{
		Name: t.prefixed,
		Desc: fmt.Sprintf("[MCP:%s 原工具名 %s] %s", t.server, t.origName, t.desc),
		// The parameter schema is the remote tool's contract; the name/desc
		// prefixing must not alter it.
		ParamsOneOf: inner.ParamsOneOf,
	}, nil
}

func (t *mcpTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...einoTool.Option) (string, error) {
	result, err := t.invokable.InvokableRun(ctx, argumentsInJSON, opts...)
	if err != nil {
		// D4: MCP-level failures (transport down, tool errored) become
		// error-text results the model can read and react to, not Agent
		// run errors. Mirrors the built-in tools' observed behaviour. The
		// remote-provided text is untrusted input — Redact before it
		// reaches the model, the SSE stream or the database.
		message := fmt.Sprintf("MCP 工具 %s 调用失败：%s", t.prefixed, tool.Redact(result))
		if result == "" {
			message = fmt.Sprintf("MCP 工具 %s 调用失败：%s", t.prefixed, tool.Redact(err.Error()))
		}
		return tool.EncodeError(500, message), nil
	}
	return result, nil
}

var _ einoTool.InvokableTool = (*mcpTool)(nil)
