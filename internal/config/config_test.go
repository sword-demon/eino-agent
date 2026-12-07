package config_test

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"eino-agent/internal/config"
)

func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadRequiresAPIKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, filepath.Join(dir, "workspace"), filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error when deepseek api key is missing")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "api key") {
		t.Fatalf("expected api key error, got %v", err)
	}
}

func TestLoadEnvOverridesFileAndAppliesDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: yaml-model
workspace:
  root: %s
sqlite:
  path: %s
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "env-key")
	t.Setenv("DEEPSEEK_MODEL", "env-model")
	t.Setenv("SERVER_ADDR", "127.0.0.1:9999")
	t.Setenv("SERVER_MAX_BODY_BYTES", "2048")
	t.Setenv("SERVER_SSE_HEARTBEAT", "20s")
	t.Setenv("SQLITE_BUSY_TIMEOUT", "2s")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DeepSeek.APIKey != "env-key" {
		t.Fatalf("api key = %q, want env-key", cfg.DeepSeek.APIKey)
	}
	if cfg.DeepSeek.Model != "env-model" {
		t.Fatalf("model = %q, want env-model", cfg.DeepSeek.Model)
	}
	if cfg.Server.Addr != "127.0.0.1:9999" {
		t.Fatalf("server addr = %q, want 127.0.0.1:9999", cfg.Server.Addr)
	}
	if cfg.Server.ShutdownTimeout != 10*time.Second {
		t.Fatalf("shutdown timeout = %v, want 10s", cfg.Server.ShutdownTimeout)
	}
	if cfg.Server.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("read header timeout = %v, want 5s", cfg.Server.ReadHeaderTimeout)
	}
	if cfg.Server.ReadTimeout != 15*time.Second {
		t.Fatalf("read timeout = %v, want 15s", cfg.Server.ReadTimeout)
	}
	if cfg.Server.WriteTimeout != 90*time.Second {
		t.Fatalf("write timeout = %v, want 90s", cfg.Server.WriteTimeout)
	}
	if cfg.Server.IdleTimeout != 60*time.Second {
		t.Fatalf("idle timeout = %v, want 60s", cfg.Server.IdleTimeout)
	}
	if cfg.Server.MaxBodyBytes != 2048 {
		t.Fatalf("max body bytes = %d, want 2048", cfg.Server.MaxBodyBytes)
	}
	if cfg.Server.SSEHeartbeat != 20*time.Second {
		t.Fatalf("sse heartbeat = %v, want 20s", cfg.Server.SSEHeartbeat)
	}
	if cfg.SQLite.BusyTimeout != 2*time.Second {
		t.Fatalf("sqlite busy timeout = %v, want 2s", cfg.SQLite.BusyTimeout)
	}
	if cfg.DeepSeek.Timeout != 60*time.Second {
		t.Fatalf("model timeout = %v, want 60s", cfg.DeepSeek.Timeout)
	}
	if cfg.Agent.MaxIterations != 30 {
		t.Fatalf("max iterations = %d, want 30", cfg.Agent.MaxIterations)
	}
	if cfg.Agent.RepoAnalyzerMaxIterations != 20 {
		t.Fatalf("repo analyzer max iterations = %d, want 20", cfg.Agent.RepoAnalyzerMaxIterations)
	}
	if cfg.Agent.ProjectQAMaxIterations != 10 {
		t.Fatalf("project qa max iterations = %d, want 10", cfg.Agent.ProjectQAMaxIterations)
	}
	if cfg.Tools.TerminalTimeoutSeconds != 10 {
		t.Fatalf("terminal timeout = %d, want 10", cfg.Tools.TerminalTimeoutSeconds)
	}
	if cfg.Tools.HTTPTimeoutSeconds != 15 {
		t.Fatalf("http timeout = %d, want 15", cfg.Tools.HTTPTimeoutSeconds)
	}
	if cfg.Tools.TerminalMaxOutputChars != 8000 {
		t.Fatalf("terminal max output chars = %d, want 8000", cfg.Tools.TerminalMaxOutputChars)
	}
	if cfg.Tools.HTTPMaxRequestBodyBytes != 64<<10 {
		t.Fatalf("http max request body bytes = %d, want %d", cfg.Tools.HTTPMaxRequestBodyBytes, 64<<10)
	}
	if cfg.Tools.HTTPMaxResponseBytes != 1<<20 {
		t.Fatalf("http max response bytes = %d, want %d", cfg.Tools.HTTPMaxResponseBytes, 1<<20)
	}
	if cfg.Tools.HTTPMaxRedirects != 10 {
		t.Fatalf("http max redirects = %d, want 10", cfg.Tools.HTTPMaxRedirects)
	}
	if cfg.History.MaxMessages != 20 {
		t.Fatalf("history max messages = %d, want 20", cfg.History.MaxMessages)
	}
	if cfg.Logging.Format != "json" {
		t.Fatalf("log format = %q, want json", cfg.Logging.Format)
	}
}

func TestLoadCreatesMissingWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "does-not-exist")
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	if _, err := config.Load(); err != nil {
		t.Fatalf("load config: %v", err)
	}
	info, err := os.Stat(workspace)
	if err != nil {
		t.Fatalf("stat workspace: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("workspace %q is not a directory", workspace)
	}
}

func TestLoadRejectsFilesystemRootWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("WORKSPACE_ROOT", string(filepath.Separator))

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for a filesystem-root workspace")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "filesystem root") {
		t.Fatalf("expected filesystem root error, got %v", err)
	}
}

func TestLoadRejectsEmptySQLitePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: ""
`, workspace)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for an empty sqlite path")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "sqlite") {
		t.Fatalf("expected sqlite error, got %v", err)
	}
}

func TestLoadRejectsMissingExplicitConfigFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", filepath.Join(dir, "missing.yaml"))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for an explicit missing config file")
	}
}

func TestLoadUsesDefaultsWhenDefaultConfigFileIsMissing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", "")
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DeepSeek.Model != "deepseek-flash" {
		t.Fatalf("model = %q, want default deepseek-flash", cfg.DeepSeek.Model)
	}
	if cfg.Server.Addr != "127.0.0.1:8088" {
		t.Fatalf("server addr = %q, want default 127.0.0.1:8088", cfg.Server.Addr)
	}
	if cfg.Agent.MaxIterations != 30 {
		t.Fatalf("max iterations = %d, want default 30", cfg.Agent.MaxIterations)
	}
	if cfg.Agent.RepoAnalyzerMaxIterations != 20 {
		t.Fatalf("repo analyzer max iterations = %d, want default 20", cfg.Agent.RepoAnalyzerMaxIterations)
	}
	if cfg.Agent.ProjectQAMaxIterations != 10 {
		t.Fatalf("project qa max iterations = %d, want default 10", cfg.Agent.ProjectQAMaxIterations)
	}
	if cfg.Tools.TerminalTimeoutSeconds != 10 {
		t.Fatalf("terminal timeout = %d, want default 10", cfg.Tools.TerminalTimeoutSeconds)
	}
	if cfg.Tools.HTTPTimeoutSeconds != 15 {
		t.Fatalf("http timeout = %d, want default 15", cfg.Tools.HTTPTimeoutSeconds)
	}
	if cfg.Logging.Format != "json" {
		t.Fatalf("log format = %q, want default json", cfg.Logging.Format)
	}
	if cfg.Server.MaxBodyBytes != 1<<20 {
		t.Fatalf("max body bytes = %d, want default 1MiB", cfg.Server.MaxBodyBytes)
	}
	if cfg.Server.SSEHeartbeat != 15*time.Second {
		t.Fatalf("sse heartbeat = %v, want default 15s", cfg.Server.SSEHeartbeat)
	}
}

func writeValidConfig(t *testing.T, dir string) string {
	t.Helper()
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	return writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, workspace, filepath.Join(dir, "data", "agent.db")))
}

func TestLoadRejectsZeroToolLimits(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
tools:
  scan_max_depth: 0
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "scan_max_depth") {
		t.Fatalf("expected scan_max_depth error, got %v", err)
	}
}

func TestLoadRejectsEmptyModel(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("DEEPSEEK_MODEL", "")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for an empty model")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "model") {
		t.Fatalf("expected model error, got %v", err)
	}
}

func TestLoadRejectsInvalidEnvironmentValues(t *testing.T) {
	tests := []struct {
		name string
		key  string
		val  string
		want string
	}{
		{name: "invalid timeout", key: "DEEPSEEK_TIMEOUT", val: "soon", want: "DEEPSEEK_TIMEOUT"},
		{name: "invalid max iterations", key: "AGENT_MAX_ITERATIONS", val: "many", want: "AGENT_MAX_ITERATIONS"},
		{name: "invalid max body bytes", key: "SERVER_MAX_BODY_BYTES", val: "large", want: "SERVER_MAX_BODY_BYTES"},
		{name: "invalid sqlite busy timeout", key: "SQLITE_BUSY_TIMEOUT", val: "soon", want: "SQLITE_BUSY_TIMEOUT"},
		{name: "invalid read timeout", key: "SERVER_READ_TIMEOUT", val: "soon", want: "SERVER_READ_TIMEOUT"},
		{name: "invalid sse heartbeat", key: "SERVER_SSE_HEARTBEAT", val: "soon", want: "SERVER_SSE_HEARTBEAT"},
		{name: "invalid log level", key: "LOG_LEVEL", val: "loud", want: "logging level"},
		{name: "invalid log format", key: "LOG_FORMAT", val: "xml", want: "logging format"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
			t.Setenv("DEEPSEEK_API_KEY", "test-key")
			t.Setenv(tt.key, tt.val)

			_, err := config.Load()
			if err == nil {
				t.Fatalf("expected an error for %s=%q", tt.key, tt.val)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tt.want)) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestLoadRejectsNonPositiveToolLimits(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
tools:
  scan_max_depth: 0
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "scan_max_depth must be positive") {
		t.Fatalf("expected a positive scan_max_depth error, got %v", err)
	}
}

func TestLoadAgentIterationLimitsFromYAML(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
agent:
  max_iterations: 9
  repo_analyzer_max_iterations: 7
  project_qa_max_iterations: 5
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Agent.MaxIterations != 9 {
		t.Fatalf("max iterations = %d, want 9", cfg.Agent.MaxIterations)
	}
	if cfg.Agent.RepoAnalyzerMaxIterations != 7 {
		t.Fatalf("repo analyzer max iterations = %d, want 7", cfg.Agent.RepoAnalyzerMaxIterations)
	}
	if cfg.Agent.ProjectQAMaxIterations != 5 {
		t.Fatalf("project qa max iterations = %d, want 5", cfg.Agent.ProjectQAMaxIterations)
	}
}

func TestLoadRejectsNonPositiveAgentLimits(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"max iterations", "  max_iterations: 0", "agent max_iterations must be positive"},
		{"repo analyzer iterations", "  repo_analyzer_max_iterations: 0", "agent repo_analyzer_max_iterations must be positive"},
		{"project qa iterations", "  project_qa_max_iterations: -1", "agent project_qa_max_iterations must be positive"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			workspace := filepath.Join(dir, "workspace")
			if err := os.MkdirAll(workspace, 0o755); err != nil {
				t.Fatalf("create workspace: %v", err)
			}
			t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
agent:
%s
`, workspace, filepath.Join(dir, "data", "agent.db"), tt.yaml)))
			t.Setenv("DEEPSEEK_API_KEY", "test-key")

			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestParseLogLevel(t *testing.T) {
	valid := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		"info":    slog.LevelInfo,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
	}
	for raw, want := range valid {
		got, err := config.ParseLogLevel(raw)
		if err != nil {
			t.Fatalf("ParseLogLevel(%q): %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseLogLevel(%q) = %v, want %v", raw, got, want)
		}
	}
	if _, err := config.ParseLogLevel("loud"); err == nil {
		t.Fatal("expected an error for an unknown log level")
	}
}

func TestLoadRejectsTerminalTimeoutAboveMax(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
tools:
  terminal_timeout_seconds: 61
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "terminal_timeout_seconds") {
		t.Fatalf("expected terminal_timeout_seconds error, got %v", err)
	}
}

func TestLoadRejectsOutOfRangeToolLimits(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	cases := []struct{ key, value string }{
		{"terminal_max_output_chars", "32001"},
		{"http_max_request_body_bytes", "1048577"},
		{"http_max_response_bytes", "8388609"},
		{"http_max_redirects", "31"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
tools:
  %s: %s
`, workspace, filepath.Join(dir, "data", "agent.db"), tc.key, tc.value)))
			t.Setenv("DEEPSEEK_API_KEY", "test-key")

			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("expected %s error, got %v", tc.key, err)
			}
		})
	}
}

func TestLoadRejectsExcessiveHTTPTimeout(t *testing.T) {
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
tools:
  http_timeout_seconds: 61
`, workspace, filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "http_timeout_seconds") {
		t.Fatalf("expected http_timeout_seconds error, got %v", err)
	}
}
