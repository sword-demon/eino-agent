package config_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/config"
)

func loadWithMCP(t *testing.T, mcpYAML string) (*config.Config, error) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
%s
`, filepath.Join(dir, "workspace"), filepath.Join(dir, "data", "agent.db"), mcpYAML)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	return config.Load()
}

func TestMCPAbsentMeansDisabled(t *testing.T) {
	cfg, err := loadWithMCP(t, "")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.MCP.Servers) != 0 {
		t.Fatalf("servers = %d, want 0 (feature off)", len(cfg.MCP.Servers))
	}
}

func TestMCPServersParsed(t *testing.T) {
	cfg, err := loadWithMCP(t, `
mcp:
  servers:
    - name: calc
      transport: http
      url: http://127.0.0.1:9000/mcp
    - name: files
      transport: stdio
      command: /usr/local/bin/mcp-files
      args: ["--verbose"]
      tools: ["read", "list"]
      enabled: false
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	servers := cfg.MCP.Servers
	if len(servers) != 2 {
		t.Fatalf("servers = %d, want 2", len(servers))
	}
	if servers[0].Name != "calc" || servers[0].Transport != "http" || servers[0].URL != "http://127.0.0.1:9000/mcp" {
		t.Fatalf("first = %+v", servers[0])
	}
	if !servers[0].IsEnabled() {
		t.Fatal("first enabled = false, want default true (absent key)")
	}
	if servers[1].Command != "/usr/local/bin/mcp-files" || len(servers[1].Args) != 1 {
		t.Fatalf("second = %+v", servers[1])
	}
	if len(servers[1].Tools) != 2 || servers[1].Tools[0] != "read" {
		t.Fatalf("second tools = %v", servers[1].Tools)
	}
	if servers[1].IsEnabled() {
		t.Fatal("second enabled = true, want false (explicitly disabled)")
	}
}

func TestMCPValidation(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"bad transport", `
mcp:
  servers:
    - name: x
      transport: ws
      url: http://x
`, "transport"},
		{"duplicate name", `
mcp:
  servers:
    - name: dup
      transport: http
      url: http://a
    - name: dup
      transport: http
      url: http://b
`, "duplicate"},
		{"empty name", `
mcp:
  servers:
    - name: ""
      transport: http
      url: http://a
`, "name"},
		{"stdio without command", `
mcp:
  servers:
    - name: s
      transport: stdio
`, "command"},
		{"http without url", `
mcp:
  servers:
    - name: h
      transport: http
`, "url"},
		{"bad url", `
mcp:
  servers:
    - name: h
      transport: http
      url: "not a url"
`, "url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadWithMCP(t, tc.yaml)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}
