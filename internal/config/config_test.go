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
	if cfg.DeepSeek.Timeout != 60*time.Second {
		t.Fatalf("model timeout = %v, want 60s", cfg.DeepSeek.Timeout)
	}
	if cfg.Agent.MaxIterations != 20 {
		t.Fatalf("max iterations = %d, want 20", cfg.Agent.MaxIterations)
	}
	if cfg.History.MaxMessages != 20 {
		t.Fatalf("history max messages = %d, want 20", cfg.History.MaxMessages)
	}
}

func TestLoadRejectsMissingWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, filepath.Join(dir, "does-not-exist"), filepath.Join(dir, "data", "agent.db"))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for a missing workspace")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "workspace") {
		t.Fatalf("expected workspace error, got %v", err)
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
