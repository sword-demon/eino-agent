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

func TestLoadStorageSkipsRuntimeValidation(t *testing.T) {
	// cmd/tokenctl only needs sqlite.path, so a host without a model key must
	// still be able to load the storage side of the configuration.
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "")

	if _, err := config.Load(); err == nil {
		t.Fatal("Load accepted a configuration without a model key")
	}

	cfg, err := config.LoadStorage()
	if err != nil {
		t.Fatalf("LoadStorage: %v", err)
	}
	if cfg.SQLite.Path == "" {
		t.Fatal("LoadStorage lost the sqlite path")
	}
	if cfg.DeepSeek.APIKey != "" {
		t.Fatalf("api key = %q, want empty", cfg.DeepSeek.APIKey)
	}
}

func TestLoadStorageRequiresSQLitePath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("SQLITE_PATH", "")

	_, err := config.LoadStorage()
	if err == nil || !strings.Contains(err.Error(), "sqlite path") {
		t.Fatalf("expected a sqlite path error, got %v", err)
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
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_RPS", "5.5")
	t.Setenv("RATE_LIMIT_BURST", "7")
	t.Setenv("RATE_LIMIT_USER_RPS", "1.5")
	t.Setenv("RATE_LIMIT_USER_BURST", "3")
	t.Setenv("CORS_ALLOWED_ORIGINS", "http://localhost:5173, https://example.com")
	t.Setenv("CORS_ALLOW_CREDENTIALS", "true")
	t.Setenv("CORS_MAX_AGE", "1h")
	t.Setenv("AGENT_DB_REPORT_MAX_ITERATIONS", "6")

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
	if cfg.RateLimit.Enabled {
		t.Fatal("rate limit enabled = true, want false")
	}
	if cfg.RateLimit.RPS != 5.5 {
		t.Fatalf("rate limit rps = %v, want 5.5", cfg.RateLimit.RPS)
	}
	if cfg.RateLimit.Burst != 7 {
		t.Fatalf("rate limit burst = %d, want 7", cfg.RateLimit.Burst)
	}
	if cfg.RateLimit.UserRPS != 1.5 {
		t.Fatalf("rate limit user rps = %v, want 1.5", cfg.RateLimit.UserRPS)
	}
	if cfg.RateLimit.UserBurst != 3 {
		t.Fatalf("rate limit user burst = %d, want 3", cfg.RateLimit.UserBurst)
	}
	if len(cfg.CORS.AllowedOrigins) != 2 ||
		cfg.CORS.AllowedOrigins[0] != "http://localhost:5173" ||
		cfg.CORS.AllowedOrigins[1] != "https://example.com" {
		t.Fatalf("cors origins = %#v", cfg.CORS.AllowedOrigins)
	}
	if !cfg.CORS.AllowCredentials {
		t.Fatal("cors allow credentials = false, want true")
	}
	if cfg.CORS.MaxAge != time.Hour {
		t.Fatalf("cors max age = %v, want 1h", cfg.CORS.MaxAge)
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
	if cfg.Agent.DBReportMaxIterations != 6 {
		t.Fatalf("db report max iterations = %d, want 6", cfg.Agent.DBReportMaxIterations)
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
	if cfg.Agent.DBReportMaxIterations != 10 {
		t.Fatalf("db report max iterations = %d, want default 10", cfg.Agent.DBReportMaxIterations)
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
	if !cfg.RateLimit.Enabled {
		t.Fatal("rate limit enabled = false, want default true")
	}
	if cfg.RateLimit.RPS != 20 {
		t.Fatalf("rate limit rps = %v, want default 20", cfg.RateLimit.RPS)
	}
	if cfg.RateLimit.Burst != 40 {
		t.Fatalf("rate limit burst = %d, want default 40", cfg.RateLimit.Burst)
	}
	// Zero means "inherit rps/burst", so the default needs no extra setting.
	if cfg.RateLimit.UserRPS != 0 {
		t.Fatalf("rate limit user rps = %v, want default 0 (inherit)", cfg.RateLimit.UserRPS)
	}
	if cfg.RateLimit.UserBurst != 0 {
		t.Fatalf("rate limit user burst = %d, want default 0 (inherit)", cfg.RateLimit.UserBurst)
	}
	if len(cfg.CORS.AllowedOrigins) != 0 {
		t.Fatalf("cors origins = %#v, want empty", cfg.CORS.AllowedOrigins)
	}
	if cfg.CORS.MaxAge != 12*time.Hour {
		t.Fatalf("cors max age = %v, want default 12h", cfg.CORS.MaxAge)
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
  db_report_max_iterations: 6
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
	if cfg.Agent.DBReportMaxIterations != 6 {
		t.Fatalf("db report max iterations = %d, want 6", cfg.Agent.DBReportMaxIterations)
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
		{"db report iterations", "  db_report_max_iterations: 0", "agent db_report_max_iterations must be positive"},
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

func TestLoadRejectsInvalidHTTPAllowedHosts(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("HTTP_ALLOWED_HOSTS", "https://example.com")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "http_allowed_hosts") {
		t.Fatalf("expected http_allowed_hosts error, got %v", err)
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

func TestLoadRejectsInvalidRateLimit(t *testing.T) {
	cases := []struct {
		name  string
		env   string
		value string
		want  string
	}{
		{name: "zero rps", env: "RATE_LIMIT_RPS", value: "0", want: "rate_limit rps"},
		{name: "zero burst", env: "RATE_LIMIT_BURST", value: "0", want: "rate_limit burst"},
		{name: "negative user rps", env: "RATE_LIMIT_USER_RPS", value: "-1", want: "RATE_LIMIT_USER_RPS"},
		{name: "negative user burst", env: "RATE_LIMIT_USER_BURST", value: "-2", want: "RATE_LIMIT_USER_BURST"},
		{name: "invalid user rps", env: "RATE_LIMIT_USER_RPS", value: "fast", want: "RATE_LIMIT_USER_RPS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
			t.Setenv("DEEPSEEK_API_KEY", "test-key")
			t.Setenv("RATE_LIMIT_ENABLED", "true")
			t.Setenv(tc.env, tc.value)

			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadRejectsNegativeUserLimitsInYAML(t *testing.T) {
	cases := []struct {
		name  string
		extra string
		want  string
	}{
		{name: "user rps", extra: "rate_limit:\n  enabled: true\n  user_rps: -1", want: "rate_limit user_rps"},
		{name: "user burst", extra: "rate_limit:\n  enabled: true\n  user_burst: -1", want: "rate_limit user_burst"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(t, tc.extra)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadAllowsNegativeUserLimitsWhenRateLimitDisabled(t *testing.T) {
	// With the limiter off neither bucket exists, so the user dimension is inert
	// the same way rps/burst are — YAML and env values behave identically.
	cases := []struct {
		name  string
		extra string
		env   map[string]string
	}{
		{
			name:  "yaml",
			extra: "rate_limit:\n  enabled: false\n  user_rps: -1\n  user_burst: -1",
		},
		{
			name: "env",
			env:  map[string]string{"RATE_LIMIT_USER_RPS": "-1", "RATE_LIMIT_USER_BURST": "-1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RATE_LIMIT_ENABLED", "false")
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			cfg, err := loadConfig(t, tc.extra)
			if err != nil {
				t.Fatalf("inert user limits should load: %v", err)
			}
			if cfg.RateLimit.UserRPS != -1 || cfg.RateLimit.UserBurst != -1 {
				t.Fatalf("user limits = %v/%d, want -1/-1", cfg.RateLimit.UserRPS, cfg.RateLimit.UserBurst)
			}
		})
	}
}

func TestLoadRejectsInvalidCORSOrigins(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "path in origin",
			env:  map[string]string{"CORS_ALLOWED_ORIGINS": "http://localhost:5173/app"},
			want: "must not include a path",
		},
		{
			name: "non http scheme",
			env:  map[string]string{"CORS_ALLOWED_ORIGINS": "ftp://example.com"},
			want: "must use http or https",
		},
		{
			name: "wildcard with credentials",
			env: map[string]string{
				"CORS_ALLOWED_ORIGINS":   "*",
				"CORS_ALLOW_CREDENTIALS": "true",
			},
			want: "wildcard",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
			t.Setenv("DEEPSEEK_API_KEY", "test-key")
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadRejectsInvalidRateLimitBool(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("RATE_LIMIT_ENABLED", "sometimes")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "RATE_LIMIT_ENABLED") {
		t.Fatalf("expected RATE_LIMIT_ENABLED error, got %v", err)
	}
}

// loadConfig appends extra top-level YAML blocks to the baseline config.
func loadConfig(t *testing.T, extra string) (*config.Config, error) {
	t.Helper()
	return loadConfigWithDeepSeek(t, "", extra)
}

func TestLoadTelemetryAndPricingDefaults(t *testing.T) {
	cfg, err := loadConfig(t, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Telemetry.ServiceName != "eino-agent" {
		t.Fatalf("service name = %q, want eino-agent", cfg.Telemetry.ServiceName)
	}
	if cfg.Telemetry.RetentionDays != 30 {
		t.Fatalf("retention days = %d, want 30", cfg.Telemetry.RetentionDays)
	}
	if cfg.Telemetry.OTLPTraceEndpoint != "" {
		t.Fatalf("otlp endpoint = %q, want empty", cfg.Telemetry.OTLPTraceEndpoint)
	}
	if cfg.Pricing.Currency != "CNY" {
		t.Fatalf("pricing currency = %q, want CNY", cfg.Pricing.Currency)
	}
	if len(cfg.Pricing.Models) != 0 || cfg.Pricing.Version != "" {
		t.Fatalf("pricing = %+v, want empty", cfg.Pricing)
	}
}

func TestLoadParsesTelemetryAndPricing(t *testing.T) {
	cfg, err := loadConfig(t, `
telemetry:
  service_name: "custom-agent"
  retention_days: 7
  otlp_trace_endpoint: "http://127.0.0.1:4318/v1/traces"
pricing:
  currency: CNY
  version: "2026-01"
  models:
    - name: deepseek-flash
      input_cache_hit: 0.025
      input_cache_miss: 0.15
      output: 0.6
`)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Telemetry.ServiceName != "custom-agent" || cfg.Telemetry.RetentionDays != 7 {
		t.Fatalf("telemetry = %+v", cfg.Telemetry)
	}
	if cfg.Telemetry.OTLPTraceEndpoint != "http://127.0.0.1:4318/v1/traces" {
		t.Fatalf("otlp endpoint = %q", cfg.Telemetry.OTLPTraceEndpoint)
	}
	if cfg.Pricing.Version != "2026-01" || len(cfg.Pricing.Models) != 1 {
		t.Fatalf("pricing = %+v", cfg.Pricing)
	}
	model := cfg.Pricing.Models[0]
	if model.Name != "deepseek-flash" || model.InputCacheHit != 0.025 ||
		model.InputCacheMiss != 0.15 || model.Output != 0.6 {
		t.Fatalf("model price = %+v", model)
	}
}

func TestValidateTelemetryAndPricing(t *testing.T) {
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{
			name:    "negative retention",
			extra:   "telemetry:\n  retention_days: -1\n",
			wantErr: "retention",
		},
		{
			name:    "bad otlp scheme",
			extra:   "telemetry:\n  otlp_trace_endpoint: \"ftp://collector:4318\"\n",
			wantErr: "otlp",
		},
		{
			name:    "empty otlp host",
			extra:   "telemetry:\n  otlp_trace_endpoint: \"http://\"\n",
			wantErr: "otlp",
		},
		{
			name: "models without version",
			extra: `
pricing:
  models:
    - name: m
      output: 1
`,
			wantErr: "version",
		},
		{
			name: "duplicate model",
			extra: `
pricing:
  version: v1
  models:
    - name: m
      output: 1
    - name: m
      output: 2
`,
			wantErr: "duplicated",
		},
		{
			name: "negative price",
			extra: `
pricing:
  version: v1
  models:
    - name: m
      output: -1
`,
			wantErr: "non-negative",
		},
		{
			name: "empty currency",
			extra: `
pricing:
  currency: ""
`,
			wantErr: "currency",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, tt.extra)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAllowsZeroRetention(t *testing.T) {
	if _, err := loadConfig(t, "telemetry:\n  retention_days: 0\n"); err != nil {
		t.Fatalf("retention_days=0 should be valid: %v", err)
	}
}

func TestLoadQuotaDefaults(t *testing.T) {
	cfg, err := loadConfig(t, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Quota.Enabled || cfg.Quota.TokenLimit != 0 || cfg.Quota.CostLimitMicros != 0 ||
		cfg.Quota.Period != "none" {
		t.Fatalf("quota defaults = %+v, want disabled with no limits", cfg.Quota)
	}
}

func TestLoadParsesQuota(t *testing.T) {
	cfg, err := loadConfig(t, `
quota:
  enabled: true
  token_limit: 100000
  cost_limit_micros: 5000000
  period: daily
`)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Quota.Enabled || cfg.Quota.TokenLimit != 100000 ||
		cfg.Quota.CostLimitMicros != 5000000 || cfg.Quota.Period != "daily" {
		t.Fatalf("quota = %+v", cfg.Quota)
	}
}

func TestValidateNormalizesQuotaPeriodCase(t *testing.T) {
	cfg, err := loadConfig(t, "quota:\n  enabled: true\n  token_limit: 100\n  period: \" Daily \"\n")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Quota.Period != "daily" {
		t.Fatalf("period = %q, want daily", cfg.Quota.Period)
	}
}

func TestQuotaEnvOverrides(t *testing.T) {
	t.Setenv("QUOTA_ENABLED", "true")
	t.Setenv("QUOTA_TOKEN_LIMIT", "50000")
	t.Setenv("QUOTA_COST_LIMIT_MICROS", "1000000")
	t.Setenv("QUOTA_PERIOD", "daily")
	cfg, err := loadConfig(t, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Quota.Enabled || cfg.Quota.TokenLimit != 50000 ||
		cfg.Quota.CostLimitMicros != 1000000 || cfg.Quota.Period != "daily" {
		t.Fatalf("quota = %+v, want env overrides applied", cfg.Quota)
	}
}

func TestValidateQuota(t *testing.T) {
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{
			name:    "negative token limit",
			extra:   "quota:\n  enabled: true\n  token_limit: -1\n  cost_limit_micros: 100\n",
			wantErr: "token_limit",
		},
		{
			name:    "negative cost limit",
			extra:   "quota:\n  enabled: true\n  token_limit: 100\n  cost_limit_micros: -5\n",
			wantErr: "cost_limit_micros",
		},
		{
			name:    "enabled without any limit",
			extra:   "quota:\n  enabled: true\n",
			wantErr: "at least one",
		},
		{
			name:    "unknown period",
			extra:   "quota:\n  enabled: true\n  token_limit: 100\n  period: weekly\n",
			wantErr: "period",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, tt.extra)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAllowsQuotaDisabledByDefault(t *testing.T) {
	// While disabled, limits and an unknown-shaped period are simply ignored:
	// validation only constrains a quota that can take effect.
	cfg, err := loadConfig(t, "quota:\n  enabled: false\n  token_limit: 100\n  period: DAILY\n")
	if err != nil {
		t.Fatalf("quota limits while disabled should be valid: %v", err)
	}
	// The period is normalized even while disabled, so downstream consumers
	// never see a raw "DAILY" from the YAML.
	if cfg.Quota.Period != "daily" {
		t.Fatalf("period = %q, want normalized to daily", cfg.Quota.Period)
	}
}

func TestLoadModelRetryAndFailoverDefaults(t *testing.T) {
	cfg, err := loadConfig(t, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DeepSeek.MaxRetries != 2 {
		t.Fatalf("max_retries = %d, want 2", cfg.DeepSeek.MaxRetries)
	}
	if cfg.DeepSeek.FallbackModel != "" || cfg.DeepSeek.FallbackBaseURL != "" || cfg.DeepSeek.FallbackAPIKey != "" {
		t.Fatalf("fallback should default to empty, got %+v", cfg.DeepSeek)
	}
}

func TestLoadModelRetryAndFailoverFromYAMLAndEnv(t *testing.T) {
	t.Setenv("DEEPSEEK_MAX_RETRIES", "4")
	t.Setenv("DEEPSEEK_FALLBACK_MODEL", "env-fallback")
	t.Setenv("DEEPSEEK_FALLBACK_BASE_URL", "https://fallback.example/v1")
	t.Setenv("DEEPSEEK_FALLBACK_API_KEY", "fallback-key")
	cfg, err := loadConfigWithDeepSeek(t, `
  max_retries: 1
  fallback_model: yaml-fallback
  fallback_base_url: https://yaml.example/v1
  fallback_api_key: yaml-key
`, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.DeepSeek.MaxRetries != 4 {
		t.Fatalf("max_retries = %d, want env override 4", cfg.DeepSeek.MaxRetries)
	}
	if cfg.DeepSeek.FallbackModel != "env-fallback" || cfg.DeepSeek.FallbackBaseURL != "https://fallback.example/v1" || cfg.DeepSeek.FallbackAPIKey != "fallback-key" {
		t.Fatalf("fallback = %+v, want env values", cfg.DeepSeek)
	}
}

func TestLoadRejectsInvalidRetryAndFailover(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{
			name:    "negative retries",
			extra:   "\n  max_retries: -1",
			wantErr: "max_retries",
		},
		{
			name:    "fallback base url without key",
			extra:   "\n  fallback_model: other-model\n  fallback_base_url: https://other.example/v1",
			wantErr: "fallback api key",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfigWithDeepSeek(t, tt.extra, "")
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

// loadConfigWithDeepSeek builds the baseline config with deepseekExtra
// appended inside the deepseek: block and extra appended as top-level blocks.
func loadConfigWithDeepSeek(t *testing.T, deepseekExtra, extra string) (*config.Config, error) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	body := fmt.Sprintf(`
deepseek:
  model: deepseek-flash%s
workspace:
  root: %s
sqlite:
  path: %s
%s
`, deepseekExtra, filepath.Join(dir, "workspace"), filepath.Join(dir, "data", "agent.db"), extra)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, body))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	return config.Load()
}

func TestLoadAllowsInertFallbackFieldsWhenFailoverDisabled(t *testing.T) {
	// D3: failover is off while fallback_model is empty, so a stray fallback
	// base URL must not fail startup.
	cfg, err := loadConfigWithDeepSeek(t, "\n  fallback_base_url: https://other.example/v1", "")
	if err != nil {
		t.Fatalf("inert fallback fields should load: %v", err)
	}
	if cfg.DeepSeek.FallbackModel != "" {
		t.Fatalf("fallback model = %q, want empty", cfg.DeepSeek.FallbackModel)
	}
}
