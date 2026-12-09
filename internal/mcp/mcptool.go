package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// toolName is the deterministic `<server>_<tool>` prefix. MCP tool names are
// not unique across servers (everyone has a "search"), so the server name is
// the namespace.
func toolName(server, orig string) string {
	return server + "_" + orig
}

// mcpTool adapts one remote MCP tool to the Eino InvokableTool interface.
// Invocation forwards arguments verbatim; errors come back as error-text
// results, never as a Go error — a failing MCP tool must degrade the same way
// a failing built-in tool does (spec D4), with the Agent run continuing.
type mcpTool struct {
	invokable tool.InvokableTool // the officialmcp-generated tool doing the actual call
	server    string
	origName  string
	desc      string
}

func newMCPTool(invokable tool.InvokableTool, server, origName, desc string) *mcpTool {
	return &mcpTool{invokable: invokable, server: server, origName: origName, desc: desc}
}

// Info declares the bridged tool under its prefixed name, with a description
// header carrying the origin so the model knows where the tool came from. The
// parameter schema is the remote tool's contract and is forwarded unchanged.
func (t *mcpTool) Info(ctx context.Context) (*schema.ToolInfo, error) {
	inner, err := t.invokable.Info(ctx)
	if err != nil {
		return nil, err
	}
	return &schema.ToolInfo{
		Name: toolName(t.server, t.origName),
		Desc: fmt.Sprintf("[MCP:%s] %s", t.server, t.desc),
		// The parameter schema is the remote tool's contract; the name/desc
		// prefixing must not alter it.
		ParamsOneOf: inner.ParamsOneOf,
	}, nil
}

func (t *mcpTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (string, error) {
	result, err := t.invokable.InvokableRun(ctx, argumentsInJSON, opts...)
	if err != nil {
		// D4: MCP-level failures (transport down, tool errored) become
		// error-text results the model can read and react to, not Agent
		// run errors. Mirrors the built-in tools' observed behaviour.
		message := fmt.Sprintf("MCP 工具 %s 调用失败：%s", toolName(t.server, t.origName), result)
		if result == "" {
			message = fmt.Sprintf("MCP 工具 %s 调用失败：%v", toolName(t.server, t.origName), err)
		}
		return encodeMCPError(message), nil
	}
	return result, nil
}

func encodeMCPError(message string) string {
	data, err := json.Marshal(struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}{Error: message, Code: 500})
	if err != nil {
		return `{"error":"mcp tool failed","code":500}`
	}
	return string(data)
}

var _ tool.InvokableTool = (*mcpTool)(nil)
