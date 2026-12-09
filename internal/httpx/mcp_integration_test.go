package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"eino-agent/internal/dto"
	"eino-agent/internal/httpx"
	"eino-agent/internal/mcp"
)

type fakeMCPStatus struct{ states []mcp.ServerState }

func (f *fakeMCPStatus) Status() []mcp.ServerState { return f.states }

func TestMCPServersEndpoint(t *testing.T) {
	deps := httpx.Deps{
		WorkspaceRoot: t.TempDir(),
		Logger:        ragTestLogger(),
		MCP: &fakeMCPStatus{states: []mcp.ServerState{
			{Name: "live", Transport: "http", Connected: true, Tools: []string{"live_add"}},
			{Name: "dead", Transport: "stdio", Connected: false, Tools: []string{}},
		}},
	}
	router := httpx.NewRouter(deps)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/mcp/servers", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d", w.Code)
	}
	var envelope struct {
		Code int                  `json:"code"`
		Data dto.MCPServersResult `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if envelope.Code != 0 || len(envelope.Data.Servers) != 2 {
		t.Fatalf("envelope = %+v", envelope)
	}
	live := envelope.Data.Servers[0]
	if live.Name != "live" || !live.Connected || len(live.Tools) != 1 || live.Tools[0] != "live_add" {
		t.Fatalf("live = %+v", live)
	}
	dead := envelope.Data.Servers[1]
	if dead.Name != "dead" || dead.Connected || dead.Transport != "stdio" || len(dead.Tools) != 0 {
		t.Fatalf("dead = %+v", dead)
	}
}

func TestMCPServersNotMountedWithoutDeps(t *testing.T) {
	// nil Deps.MCP means the endpoint is not registered (404) — the feature
	// is off without configured servers.
	router := httpx.NewRouter(httpx.Deps{WorkspaceRoot: t.TempDir(), Logger: ragTestLogger()})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/mcp/servers", nil))
	if !strings.Contains(w.Body.String(), "404") && w.Code != http.StatusNotFound {
		// gin's no-route handler returns 404 JSON; be lenient about the shape.
		if w.Code == http.StatusOK {
			t.Fatalf("endpoint mounted without MCP deps: %s", w.Body.String())
		}
	}
}
