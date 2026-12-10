package config_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"eino-agent/internal/config"
)

// validSecret is a throwaway fixture; real deployments inject AUTH_JWT_SECRET.
const validSecret = "0123456789abcdef0123456789abcdef"

func authConfigBody(dir string) string {
	return fmt.Sprintf(`
deepseek:
  model: deepseek-flash
workspace:
  root: %s
sqlite:
  path: %s
`, filepath.Join(dir, "workspace"), filepath.Join(dir, "data", "agent.db"))
}

func TestAuthDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, authConfigBody(dir)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.Auth.Enabled {
		t.Fatal("auth enabled = true, want false")
	}
	if cfg.Auth.JWTSecret != "" {
		t.Fatalf("auth jwt secret = %q, want empty", cfg.Auth.JWTSecret)
	}
}

func TestAuthEnabledRequiresSecret(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, authConfigBody(dir)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("AUTH_ENABLED", "true")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error when auth is enabled without a secret")
	}
	if !strings.Contains(err.Error(), "AUTH_JWT_SECRET") {
		t.Fatalf("expected an AUTH_JWT_SECRET hint, got %v", err)
	}
}

func TestAuthEnabledAcceptsEnvSecret(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, authConfigBody(dir)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("AUTH_ENABLED", "true")
	t.Setenv("AUTH_JWT_SECRET", validSecret)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.Auth.Enabled {
		t.Fatal("auth enabled = false, want true")
	}
	if cfg.Auth.JWTSecret != validSecret {
		t.Fatalf("auth jwt secret = %q, want env value", cfg.Auth.JWTSecret)
	}
}

func TestAuthEnabledRejectsPaddedSecret(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, authConfigBody(dir)+fmt.Sprintf(`
auth:
  enabled: true
  jwt_secret: "  %s  "
`, validSecret)))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for a jwt secret with surrounding whitespace")
	}
	if !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("expected a whitespace error, got %v", err)
	}
}

func TestAuthEnabledRejectsShortSecretFromYAML(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("CONFIG_PATH", writeConfig(t, dir, authConfigBody(dir)+`
auth:
  enabled: true
  jwt_secret: too-short
`))
	t.Setenv("DEEPSEEK_API_KEY", "test-key")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected an error for a short jwt secret")
	}
	if !strings.Contains(err.Error(), "at least 32 bytes") {
		t.Fatalf("expected a length error, got %v", err)
	}
}
