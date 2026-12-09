package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/config"
)

func TestEmbeddingDefaultsWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("EMBEDDING_API_KEY", "")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Embedding.BaseURL != "https://api.siliconflow.cn/v1" {
		t.Fatalf("base_url = %q", cfg.Embedding.BaseURL)
	}
	if cfg.Embedding.APIKey != "" {
		t.Fatalf("api_key = %q, want empty", cfg.Embedding.APIKey)
	}
	if cfg.Embedding.BatchSize != 16 {
		t.Fatalf("batch_size = %d, want 16", cfg.Embedding.BatchSize)
	}
}

func TestEmbeddingEnvOverridesAPIKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  api_key: from-yaml
  model: yaml-model
%s
`, validConfigBody(t, dir))))
	t.Setenv("EMBEDDING_API_KEY", "sk-env")
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Embedding.APIKey != "sk-env" {
		t.Fatalf("api_key = %q, want env override", cfg.Embedding.APIKey)
	}
}

func TestEmbeddingEnvOverrides(t *testing.T) {
	// EMBEDDING_BASE_URL / EMBEDDING_MODEL 覆盖 yaml 同名项（e2e mock 模式
	// 靠它们把 base_url 指到本地假供应商）。
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("EMBEDDING_API_KEY", "sk-env")
	t.Setenv("EMBEDDING_BASE_URL", "http://127.0.0.1:9")
	t.Setenv("EMBEDDING_MODEL", "env-model")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Embedding.BaseURL != "http://127.0.0.1:9" {
		t.Fatalf("base_url = %q, want env override", cfg.Embedding.BaseURL)
	}
	if cfg.Embedding.Model != "env-model" {
		t.Fatalf("model = %q, want env override", cfg.Embedding.Model)
	}
}

func TestEmbeddingNoAPIKeyIsValid(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeValidConfig(t, dir))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("EMBEDDING_API_KEY", "")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("missing api_key must load (degrade mode): %v", err)
	}
	if cfg.Embedding.APIKey != "" {
		t.Fatalf("api_key = %q", cfg.Embedding.APIKey)
	}
}

func TestEmbeddingModelRequiredWithAPIKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  api_key: sk-x
%s
`, validConfigBody(t, dir))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("EMBEDDING_API_KEY", "")
	os.Unsetenv("EMBEDDING_API_KEY")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "embedding") {
		t.Fatalf("err = %v, want embedding model error", err)
	}
}

func TestEmbeddingInvalidBaseURLFails(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  api_key: sk-x
  model: m
  base_url: "://bad"
%s
`, validConfigBody(t, dir))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	os.Unsetenv("EMBEDDING_API_KEY")

	_, err := config.Load()
	if err == nil || !strings.Contains(err.Error(), "embedding") {
		t.Fatalf("err = %v, want embedding base_url error", err)
	}
}

func TestEmbeddingBatchSizeValidation(t *testing.T) {
	t.Run("zero with api_key fails", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  api_key: sk-x
  model: m
  batch_size: 0
%s
`, validConfigBody(t, dir))))
		t.Setenv("DEEPSEEK_API_KEY", "test-key")
		os.Unsetenv("EMBEDDING_API_KEY")

		if _, err := config.Load(); err == nil {
			t.Fatal("batch_size 0 with api_key: want error")
		}
	})
	t.Run("zero without api_key loads", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  batch_size: 0
%s
`, validConfigBody(t, dir))))
		t.Setenv("DEEPSEEK_API_KEY", "test-key")
		t.Setenv("EMBEDDING_API_KEY", "")

		if _, err := config.Load(); err != nil {
			t.Fatalf("batch_size 0 without api_key must load: %v", err)
		}
	})
}

func TestEmbeddingFullConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, fmt.Sprintf(`
embedding:
  api_key: sk-y
  model: BAAI/bge-m3
  base_url: https://api.example.com/v1
  batch_size: 32
%s
`, validConfigBody(t, dir))))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	// Only unset-env leaves the YAML value alone; an empty env var overrides it.
	os.Unsetenv("EMBEDDING_API_KEY")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Embedding.APIKey != "sk-y" || cfg.Embedding.Model != "BAAI/bge-m3" ||
		cfg.Embedding.BaseURL != "https://api.example.com/v1" || cfg.Embedding.BatchSize != 32 {
		t.Fatalf("embedding = %+v", cfg.Embedding)
	}
}

// validConfigBody returns the minimal valid YAML body so embedding snippets
// can be spliced on top of it.
func validConfigBody(t *testing.T, dir string) string {
	t.Helper()
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	return fmt.Sprintf(`deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, workspace, filepath.Join(dir, "data", "agent.db"))
}
