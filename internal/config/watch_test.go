package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/viper"
)

// newTestViper mirrors the instance Watch builds so reload semantics can be
// tested without starting a watcher.
func newTestViper(t *testing.T, content string) *viper.Viper {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	v := viper.New()
	setDefaults(v)
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read config: %v", err)
	}
	return v
}

func TestReloadViperAppliesFileValues(t *testing.T) {
	v := newTestViper(t, "rate_limit:\n  user_rps: 1\n  user_burst: 3\n")
	fromFile, effective := reloadViper(v)
	if effective == nil {
		t.Fatal("reloadViper returned nil")
	}
	if effective.RateLimit.UserRPS != 1 || effective.RateLimit.UserBurst != 3 {
		t.Fatalf("effective = %+v, want user 1/3", effective.RateLimit)
	}
	if fromFile.RateLimit != effective.RateLimit {
		t.Fatalf("file and effective differ without env: %+v vs %+v", fromFile.RateLimit, effective.RateLimit)
	}
}

// Environment variables keep startup precedence: a file edit cannot override
// them, and the file copy still reports what the operator wrote (used for the
// pinned-field warning).
func TestReloadViperKeepsEnvPrecedence(t *testing.T) {
	t.Setenv("RATE_LIMIT_USER_RPS", "7")
	t.Setenv("RATE_LIMIT_USER_BURST", "9")
	v := newTestViper(t, "rate_limit:\n  user_rps: 1\n  user_burst: 3\n")

	fromFile, effective := reloadViper(v)
	if effective == nil {
		t.Fatal("reloadViper returned nil")
	}
	if effective.RateLimit.UserRPS != 7 || effective.RateLimit.UserBurst != 9 {
		t.Fatalf("effective = %+v, want env 7/9", effective.RateLimit)
	}
	if fromFile.RateLimit.UserRPS != 1 || fromFile.RateLimit.UserBurst != 3 {
		t.Fatalf("file copy = %+v, want file 1/3", fromFile.RateLimit)
	}
}

func TestReloadViperRejectsInvalidEnvValue(t *testing.T) {
	t.Setenv("RATE_LIMIT_USER_RPS", "not-a-number")
	v := newTestViper(t, "rate_limit:\n  enabled: true\n  rps: 20\n  burst: 40\n")
	_, effective := reloadViper(v)
	if effective != nil {
		t.Fatalf("effective = %+v, want nil for a bad env value", effective)
	}
}

// Watch must deliver the initial config synchronously and again on file edits.
func TestWatchDeliversFileChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	write := func(userRPS int) {
		t.Helper()
		content := "rate_limit:\n  user_rps: " + strconv.Itoa(userRPS) + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	write(1)
	t.Setenv("CONFIG_PATH", path)

	updates := make(chan *Config, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Watch(ctx, func(cfg *Config) { updates <- cfg }, nil)
	}()

	first := receive(t, updates)
	if first.RateLimit.UserRPS != 1 {
		t.Fatalf("initial user_rps = %v, want 1", first.RateLimit.UserRPS)
	}
	// viper registers its fsnotify watcher just after the synchronous delivery;
	// give it a moment so the edit is not missed.
	time.Sleep(300 * time.Millisecond)

	write(5)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case cfg := <-updates:
			if cfg.RateLimit.UserRPS == 5 {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("Watch returned %v, want context.Canceled", err)
				}
				return
			}
		case <-deadline:
			t.Fatal("file change was not delivered within 5s")
		}
	}
}

func receive(t *testing.T, updates <-chan *Config) *Config {
	t.Helper()
	select {
	case cfg := <-updates:
		return cfg
	case <-time.After(5 * time.Second):
		t.Fatal("no config delivered")
		return nil
	}
}
