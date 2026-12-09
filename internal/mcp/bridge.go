package mcp

import (
	"context"
	"fmt"
	"log/slog"

	officialmcp "github.com/cloudwego/eino-ext/components/tool/mcp/officialmcp"
	einoTool "github.com/cloudwego/eino/components/tool"

	"eino-agent/internal/tool"
)

// BridgeTools converts the connected server's tools into agent-ready Eino
// tools: each one gets a deterministic `<server>_<tool>` name (MCP tool names
// collide across servers, so the prefix is the conflict resolution), a
// description header naming its origin, and the shared observed wrapper so
// tool_call/tool_result events flow like built-in tools.
//
// Tools that do not implement InvokableTool are skipped with a warning; a
// tool whose schema cannot be read fails the whole server (the agent cannot
// call it blind). A nil logger just skips the warning.
func BridgeTools(ctx context.Context, client *Client, whitelist []string, logger *slog.Logger) ([]einoTool.BaseTool, error) {
	tools, err := officialmcp.GetTools(ctx, &officialmcp.Config{
		Cli:          client.Session(),
		ToolNameList: whitelist,
	})
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: fetch tools: %w", client.config.Name, err)
	}

	serverName := client.config.Name
	bridged := make([]einoTool.BaseTool, 0, len(tools))
	for _, base := range tools {
		invokable, ok := base.(einoTool.InvokableTool)
		if !ok {
			if logger != nil {
				name := "unknown"
				if info, infoErr := base.Info(ctx); infoErr == nil {
					name = info.Name
				}
				logger.Warn("mcp tool is not invokable, skipping", "server", serverName, "tool", name)
			}
			continue
		}
		info, err := invokable.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("mcp server %q: tool info: %w", serverName, err)
		}
		bridged = append(bridged, tool.NewObserved(
			newMCPTool(invokable, serverName, info.Name, info.Desc),
			toolName(serverName, info.Name),
		))
	}
	return bridged, nil
}
