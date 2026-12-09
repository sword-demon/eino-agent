package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"eino-agent/internal/mcp"
)

// connectedHTTPClient returns a Client connected to the in-process test
// server (see client_test.go for the server with add + secret tools).
func connectedHTTPClient(t *testing.T) *mcp.Client {
	t.Helper()
	ts := startHTTPServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "calc", Transport: "http", URL: ts.URL + "/mcp"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// connectedStdioClient returns a Client to the re-exec stdio helper server
// (echo tool), named "stdio-test".
func connectedStdioClient(t *testing.T) *mcp.Client {
	t.Helper()
	return connectNamedStdioClient(t, "stdio-test")
}

// connectNamedHTTPClient connects to a freshly-started in-process http test
// server under the given client-side server name.
func connectNamedHTTPClient(t *testing.T, name string) *mcp.Client {
	t.Helper()
	ts := startHTTPServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: name, Transport: "http", URL: ts.URL + "/mcp"})
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// connectNamedStdioClient spawns the stdio helper under the given name.
func connectNamedStdioClient(t *testing.T, name string) *mcp.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	helper := reexecHelperCommand()
	client, err := mcp.NewClient(ctx, mcp.ServerConfig{
		Name:      name,
		Transport: "stdio",
		Command:   helper.Path,
		Args:      helper.Args[1:],
		Env:       append(os.Environ(), "BE_MCP_HELPER=1"),
	})
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestBridgeToolsPrefixesAndForwards(t *testing.T) {
	client := connectedHTTPClient(t)
	ctx := context.Background()

	tools, _, err := mcp.BridgeTools(ctx, client, []string{"add"}, nil)
	if err != nil {
		t.Fatalf("bridge: %v", err)
	}
	if len(tools) != 1 {
		t.Fatalf("tools = %d, want 1 (whitelist)", len(tools))
	}

	invokable, ok := tools[0].(tool.InvokableTool)
	if !ok {
		t.Fatal("bridged tool does not implement InvokableTool")
	}
	info, err := invokable.Info(ctx)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Name != "calc_add" {
		t.Fatalf("name = %q, want calc_add (prefix)", info.Name)
	}
	if !strings.HasPrefix(info.Desc, "[MCP:calc 原工具名 add]") {
		t.Fatalf("desc = %q, want [MCP:calc 原工具名 add] origin header", info.Desc)
	}

	// Whitelist filtering: without it both tools bridge.
	all, _, err := mcp.BridgeTools(ctx, client, nil, nil)
	if err != nil {
		t.Fatalf("bridge all: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("all tools = %d, want 2", len(all))
	}

	// Real call roundtrip: arguments forward, result comes back.
	result, err := invokable.InvokableRun(ctx, `{"a":2,"b":3}`)
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if !strings.Contains(result, "5") {
		t.Fatalf("result = %q, want 5", result)
	}
}

func TestBridgeToolsSameNameDifferentServers(t *testing.T) {
	// The same original tool name ("add") on two differently-named servers
	// must produce two distinct prefixed names — the prefix is the namespace
	// and the second registration must not overwrite the first.
	ctx := context.Background()

	first := connectNamedHTTPClient(t, "calc")
	firstTools, _, err := mcp.BridgeTools(ctx, first, []string{"add"}, nil)
	if err != nil {
		t.Fatalf("bridge calc: %v", err)
	}
	firstInfo, _ := firstTools[0].(tool.InvokableTool).Info(ctx)
	if firstInfo.Name != "calc_add" {
		t.Fatalf("calc name = %q, want calc_add", firstInfo.Name)
	}

	second := connectNamedHTTPClient(t, "calc2")
	secondTools, _, err := mcp.BridgeTools(ctx, second, []string{"add"}, nil)
	if err != nil {
		t.Fatalf("bridge calc2: %v", err)
	}
	secondInfo, _ := secondTools[0].(tool.InvokableTool).Info(ctx)
	if secondInfo.Name != "calc2_add" {
		t.Fatalf("calc2 name = %q, want calc2_add", secondInfo.Name)
	}
	if secondInfo.Name == firstInfo.Name {
		t.Fatal("two servers exposing the same tool name must collide into distinct prefixed names")
	}
}

func TestBridgeToolsErrorDegradesToResult(t *testing.T) {
	ts := startHTTPServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "calc", Transport: "http", URL: ts.URL + "/mcp"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	tools, _, err := mcp.BridgeTools(ctx, client, []string{"secret"}, nil)
	if err != nil {
		t.Fatalf("bridge: %v", err)
	}
	// The secret tool returns an MCP IsError result; the bridge must surface
	// it as an error-text result, not a Go error.
	invokable := tools[0].(tool.InvokableTool)
	result, err := invokable.InvokableRun(ctx, `{}`)
	if err != nil {
		t.Fatalf("mcp-level tool error must not error the agent run: %v", err)
	}
	var decoded struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}
	if err := json.Unmarshal([]byte(result), &decoded); err != nil {
		t.Fatalf("result is not an error envelope: %q", result)
	}
	if decoded.Code != 500 || decoded.Error == "" {
		t.Fatalf("envelope = %+v, want code 500 with error text", decoded)
	}
}

func TestBridgeToolsFailsOnClosedClient(t *testing.T) {
	// A closed client makes GetTools fail: BridgeTools returns the error so
	// the caller (main wiring) can degrade that one server.
	client := connectedHTTPClient(t)
	_ = client.Close()
	ctx := context.Background()

	if _, _, err := mcp.BridgeTools(ctx, client, nil, nil); err == nil {
		t.Fatal("bridge on closed client: want error")
	}
}

type nonInvokableTool struct{}

func (nonInvokableTool) Info(context.Context) (*mcpsdk.Tool, error) { return nil, nil }

// (The non-InvokableTool skip branch is defensive: officialmcp's public API
// always returns invokable tools, so it is not reachable through a real
// server. The Warn-and-skip behaviour stays simple enough to read without a
// fake-harness test that would only test the fake.)
