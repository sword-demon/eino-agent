package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"eino-agent/internal/mcp"
)

// startHTTPServer spins up an in-process official go-sdk MCP server with two
// tools, served over streamable HTTP on an httptest server.
func startHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	return startHTTPServerNamed(t, "test-mcp")
}

// startHTTPServerNamed is startHTTPServer with a configurable server name,
// for tests that need two servers presenting the same tool name.
func startHTTPServerNamed(t *testing.T, name string) *httptest.Server {
	t.Helper()
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: name, Version: "1.0.0"}, nil)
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
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "secret", Description: "only listed without whitelist"},
		func(ctx context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "s"}}, IsError: true}, nil, nil
		})
	ts := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, nil))
	t.Cleanup(ts.Close)
	return ts
}

func TestConnectHTTPAndListTools(t *testing.T) {
	ts := startHTTPServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "calc", Transport: "http", URL: ts.URL + "/mcp"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	tools, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	byName := map[string]string{}
	for _, tool := range tools {
		byName[tool.Name] = tool.Description
	}
	if byName["add"] != "add two numbers" {
		t.Fatalf("add description = %q", byName["add"])
	}

	filtered, err := client.ListTools(ctx, []string{"add"})
	if err != nil {
		t.Fatalf("list tools filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Name != "add" {
		t.Fatalf("filtered = %+v, want only add", filtered)
	}
}

func TestConnectFailureIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "x", Transport: "http", URL: "http://127.0.0.1:1/mcp"}); err == nil {
		t.Fatal("unreachable url: want error")
	}
	if _, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "x", Transport: "stdio", Command: "/nonexistent/mcp-server-xyz"}); err == nil {
		t.Fatal("nonexistent command: want error")
	}
	if _, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "x", Transport: "ws"}); err == nil {
		t.Fatal("unsupported transport: want error")
	}
	if _, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "", Transport: "http", URL: "http://x"}); err == nil {
		t.Fatal("empty name: want error")
	}
}

func TestConnectStdioChildProcess(t *testing.T) {
	// Re-exec this test binary as a stdio MCP server (TestHelperProcess
	// pattern): a real child process through CommandTransport.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	helper := reexecHelperCommand()
	client, err := mcp.NewClient(ctx, mcp.ServerConfig{
		Name:      "stdio-test",
		Transport: "stdio",
		Command:   helper.Path,
		Args:      helper.Args[1:],
		Env:       append(os.Environ(), "BE_MCP_HELPER=1"),
	})
	if err != nil {
		t.Fatalf("connect stdio: %v", err)
	}
	defer client.Close()

	tools, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools) == 0 {
		t.Fatal("no tools listed over stdio")
	}

	result, err := client.Session().CallTool(ctx, &mcpsdk.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"text": "hello-mcp"},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool result is error: %+v", result.Content)
	}
	if len(result.Content) == 0 {
		t.Fatal("empty content")
	}
	text, ok := result.Content[0].(*mcpsdk.TextContent)
	if !ok || text.Text != "hello-mcp" {
		t.Fatalf("content = %#v, want text hello-mcp", result.Content[0])
	}
}

// TestHelperMCPServer is not a real test: when re-executed with
// -test.run=TestHelperMCPServer it runs a stdio MCP server on stdin/stdout.
// It must never call t.Skip/Fatal — any framework output on stdout corrupts
// the JSON-RPC byte stream the parent is reading.
func TestHelperMCPServer(t *testing.T) {
	if os.Getenv("BE_MCP_HELPER") == "" {
		return
	}
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "helper-mcp", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Text string `json:"text" jsonschema:"text to echo back"`
	}
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "echo", Description: "echo the text back"},
		func(ctx context.Context, req *mcpsdk.CallToolRequest, args echoArgs) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{
				&mcpsdk.TextContent{Text: args.Text},
			}}, nil, nil
		})
	ctx := context.Background()
	if err := server.Run(ctx, &mcpsdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, "helper server:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// reexecHelperCommand builds the exec command for the stdio helper server
// (this test binary re-running TestHelperMCPServer in helper mode).
func reexecHelperCommand() *exec.Cmd {
	return exec.Command(os.Args[0], "-test.run=TestHelperMCPServer") //nolint:gosec // re-exec of the test binary, standard helper pattern
}
