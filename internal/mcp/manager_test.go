package mcp_test

import (
	"context"
	"testing"
	"time"

	"eino-agent/internal/mcp"
)

// TestManagerMixedServers tests the degrade semantics end to end: one
// reachable server (in-process http), one unreachable — the manager reports
// connected=true/false truthfully, holds only the live session, and Close is
// clean.
func TestManagerMixedServers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	ts := startHTTPServer(t)
	live, err := mcp.NewClient(ctx, mcp.ServerConfig{Name: "live", Transport: "http", URL: ts.URL + "/mcp"})
	if err != nil {
		t.Fatalf("connect live: %v", err)
	}

	configs := []mcp.ServerConfig{
		{Name: "live", Transport: "http", URL: ts.URL + "/mcp"},
		{Name: "dead", Transport: "http", URL: "http://127.0.0.1:1/mcp"},
	}
	clients := map[string]*mcp.Client{"live": live}
	manager := mcp.NewManager(configs, clients, map[string][]string{"live": {"live_add", "live_secret"}})
	defer func() {
		if err := manager.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	}()

	states := manager.Status()
	if len(states) != 2 {
		t.Fatalf("states = %d, want 2", len(states))
	}
	byName := map[string]mcp.ServerState{}
	for _, state := range states {
		byName[state.Name] = state
	}
	liveState := byName["live"]
	if !liveState.Connected || len(liveState.Tools) != 2 || liveState.Tools[0] != "live_add" {
		t.Fatalf("live state = %+v", liveState)
	}
	deadState := byName["dead"]
	if deadState.Connected || len(deadState.Tools) != 0 {
		t.Fatalf("dead state = %+v, want connected=false, no tools", deadState)
	}
}

// TestManagerNoServers pins the main-wiring contract: an empty config list
// produces an empty manager and the endpoint has nothing to report.
func TestManagerNoServers(t *testing.T) {
	manager := mcp.NewManager(nil, nil, nil)
	states := manager.Status()
	if len(states) != 0 {
		t.Fatalf("states = %d, want 0", len(states))
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}
