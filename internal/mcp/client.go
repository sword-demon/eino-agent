// Package mcp connects to external MCP servers and bridges their tools into
// the agent toolset. Clients are plain wrappers over the official MCP Go
// SDK; failures are returned as errors so callers decide the degrade
// behaviour (spec D4: an unreachable MCP server must not block the service).
package mcp

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Client is one connected MCP server session.
type Client struct {
	session *mcp.ClientSession
	config  ServerConfig
}

// ServerConfig is the connection-relevant slice of config.MCPServerConfig,
// re-declared here so this package does not depend on internal/config.
type ServerConfig struct {
	Name      string
	Transport string // stdio | http
	Command   string
	Args      []string
	Env       []string // stdio child process env; nil inherits the parent
	URL       string
}

// NewClient connects to the server described by cfg and returns a ready
// session (Initialize has completed — go-sdk's Client.Connect does it).
func NewClient(ctx context.Context, cfg ServerConfig) (*Client, error) {
	if cfg.Name == "" {
		return nil, errors.New("mcp server name is required")
	}
	var transport mcp.Transport
	switch cfg.Transport {
	case "stdio":
		if cfg.Command == "" {
			return nil, fmt.Errorf("mcp server %q: command is required for stdio transport", cfg.Name)
		}
		cmd := exec.Command(cfg.Command, cfg.Args...) //nolint:gosec // command comes from operator config, by design
		cmd.Env = cfg.Env
		transport = &mcp.CommandTransport{Command: cmd}
	case "http":
		if cfg.URL == "" {
			return nil, fmt.Errorf("mcp server %q: url is required for http transport", cfg.Name)
		}
		transport = &mcp.StreamableClientTransport{Endpoint: cfg.URL}
	default:
		return nil, fmt.Errorf("mcp server %q: unsupported transport %q", cfg.Name, cfg.Transport)
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "eino-agent", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: connect: %w", cfg.Name, err)
	}
	return &Client{session: session, config: cfg}, nil
}

// ToolDefinition is one tool listed by the server.
type ToolDefinition struct {
	Name        string
	Description string
}

// ListTools returns the server's tool definitions. A whitelist filters the
// result by original tool name; nil/empty means all tools.
func (c *Client) ListTools(ctx context.Context, whitelist []string) ([]ToolDefinition, error) {
	result, err := c.session.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp server %q: list tools: %w", c.config.Name, err)
	}
	allowed := make(map[string]bool, len(whitelist))
	for _, name := range whitelist {
		allowed[name] = true
	}
	tools := make([]ToolDefinition, 0, len(result.Tools))
	for _, tool := range result.Tools {
		if tool == nil {
			continue
		}
		if len(allowed) > 0 && !allowed[tool.Name] {
			continue
		}
		tools = append(tools, ToolDefinition{Name: tool.Name, Description: tool.Description})
	}
	return tools, nil
}

// Session exposes the underlying go-sdk session for tool bridging.
func (c *Client) Session() *mcp.ClientSession {
	return c.session
}

// Config returns the server config this client connected to.
func (c *Client) Config() ServerConfig {
	return c.config
}

// Close terminates the session (and the stdio child process, if any).
func (c *Client) Close() error {
	if c.session == nil {
		return nil
	}
	return c.session.Close()
}
