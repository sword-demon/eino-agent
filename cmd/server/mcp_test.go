package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"eino-agent/internal/config"
	"eino-agent/internal/mcp"
)

func mcpTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

// TestConnectMCPServersMixedDegradation is the wiring-level degrade test the
// ticket asks for: one reachable server and one unreachable — the run starts
// (no error), the live server's tools are returned, and the manager reports
// connected=false for the dead one.
func TestConnectMCPServersMixedDegradation(t *testing.T) {
	ts := startMCPTestServer(t)

	servers := []config.MCPServerConfig{
		{Name: "live", Transport: "http", URL: ts + "/mcp"},
		{Name: "dead", Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	}
	manager, tools := connectMCPServers(context.Background(), servers, mcpTestLogger())
	if manager == nil {
		t.Fatal("manager = nil, want non-nil (one server connected)")
	}
	defer func() {
		if err := manager.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}()
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2 (live server's add + secret)", len(tools))
	}

	states := manager.Status()
	byName := map[string]mcp.ServerState{}
	for _, state := range states {
		byName[state.Name] = state
	}
	if !byName["live"].Connected || len(byName["live"].Tools) != 2 {
		t.Fatalf("live state = %+v, want connected with 2 tools", byName["live"])
	}
	if byName["dead"].Connected || len(byName["dead"].Tools) != 0 {
		t.Fatalf("dead state = %+v, want connected=false no tools", byName["dead"])
	}
}

// TestConnectMCPServersAllDeadReturnsNilManager pins the typed-nil guard:
// when nothing connects, the manager is nil and the caller must leave
// Deps.MCP a true nil interface (the status endpoint stays unmounted).
func TestConnectMCPServersAllDeadReturnsNilManager(t *testing.T) {
	servers := []config.MCPServerConfig{
		{Name: "dead", Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	}
	manager, tools := connectMCPServers(context.Background(), servers, mcpTestLogger())
	if manager != nil {
		t.Fatal("manager = non-nil, want nil (nothing connected)")
	}
	if len(tools) != 0 {
		t.Fatalf("tools = %d, want 0", len(tools))
	}
}

// TestConnectMCPServersDisabledAndEmpty covers the skip paths: an empty list
// and an explicitly disabled server both yield nil manager, zero tools.
func TestConnectMCPServersDisabledAndEmpty(t *testing.T) {
	disabled := false
	servers := []config.MCPServerConfig{
		{Name: "off", Transport: "http", URL: "http://127.0.0.1:1/mcp", Enabled: &disabled},
	}
	manager, tools := connectMCPServers(context.Background(), servers, mcpTestLogger())
	if manager != nil || len(tools) != 0 {
		t.Fatalf("disabled server: manager=%v tools=%d, want nil/0", manager, len(tools))
	}

	manager, tools = connectMCPServers(context.Background(), nil, mcpTestLogger())
	if manager != nil || len(tools) != 0 {
		t.Fatalf("empty list: manager=%v tools=%d, want nil/0", manager, len(tools))
	}
}

// TestConnectMCPServersWhitelistFlowsToBridge pins the config.tools path:
// only whitelisted tools are bridged.
func TestConnectMCPServersWhitelistFlowsToBridge(t *testing.T) {
	ts := startMCPTestServer(t)
	servers := []config.MCPServerConfig{
		{Name: "live", Transport: "http", URL: ts + "/mcp", Tools: []string{"add"}},
	}
	manager, tools := connectMCPServers(context.Background(), servers, mcpTestLogger())
	if manager == nil {
		t.Fatal("manager = nil")
	}
	// Test cleanup: a Close failure here must not mask the assertions above.
	defer func() { _ = manager.Close() }()
	if len(tools) != 1 {
		t.Fatalf("tools = %d, want 1 (whitelist add)", len(tools))
	}
	states := manager.Status()
	if len(states) != 1 || len(states[0].Tools) != 1 || states[0].Tools[0] != "live_add" {
		t.Fatalf("states = %+v, want single server with live_add", states)
	}
}

// startMCPTestServer spins up an in-process official go-sdk MCP server
// (add + secret tools) on streamable HTTP, mirroring internal/mcp's test
// server (that one is test-package-private).
func startMCPTestServer(t *testing.T) string {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "wiring-test-mcp", Version: "1.0.0"}, nil)
	type addArgs struct {
		A float64 `json:"a" jsonschema:"first addend"`
		B float64 `json:"b" jsonschema:"second addend"`
	}
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "add", Description: "add two numbers"},
		func(ctx context.Context, req *mcpsdk.CallToolRequest, args addArgs) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{
				&mcpsdk.TextContent{Text: strconv.FormatFloat(args.A+args.B, 'f', -1, 64)},
			}}, nil, nil
		})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "secret", Description: "second tool"},
		func(ctx context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "s"}}, IsError: true}, nil, nil
		})
	ts := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, nil))
	t.Cleanup(ts.Close)
	return ts.URL
}
