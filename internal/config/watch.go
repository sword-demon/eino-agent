package config

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/viper"
)

// Watch starts a long-running config file watch on the same path that Load()
// would use. It owns its own viper instance so the Load/LoadStorage callers
// are unaffected. The first call to onChange happens synchronously before
// Watch returns, so callers can use it to initialise hot-reloadable state
// without a separate Load() call.
//
// Environment variables keep the precedence they have at startup: they win
// over the file on every reload. A field that is pinned by an env var
// therefore cannot be changed by editing config.yaml, and Watch logs a
// warning naming those fields instead of applying the file value silently.
//
// sighupCh, when non-nil, triggers an immediate reload on each received signal.
// Both SIGHUP and file-watch go through the same reload path.
//
// When ctx is cancelled Watch returns ctx.Err(). viper v1.21 has no API to stop
// its internal fsnotify goroutine, so that one lives until the process exits;
// it only fires the callback registered here. Errors from individual reloads
// are logged and do not terminate the watch loop.
func Watch(ctx context.Context, onChange func(*Config), sighupCh <-chan os.Signal) error {
	path := strings.TrimSpace(os.Getenv("CONFIG_PATH"))
	if path == "" {
		path = defaultConfigPath
	}

	v := viper.New()
	setDefaults(v)
	v.SetConfigFile(path)

	if err := v.ReadInConfig(); err != nil {
		if _, notExist := err.(*os.PathError); !notExist {
			slog.Warn("config watch: cannot read config file; using defaults", "path", path, "error", err)
		}
	}

	// First synchronous delivery so the caller can seed all hot-reloadable
	// state before the server starts accepting requests.
	deliver(v, onChange)

	// Register the callback before starting the watcher: WatchConfig launches a
	// goroutine that reads the callback, so the reverse order is a data race.
	v.OnConfigChange(func(_ fsnotify.Event) {
		deliver(v, onChange)
	})
	v.WatchConfig()

	for {
		select {
		case _, ok := <-sighupCh:
			if !ok {
				// nil channel or closed: skip gracefully
				<-ctx.Done()
				return ctx.Err()
			}
			// Re-read the file through the same viper instance so SIGHUP and
			// the file-watch path share one reload implementation.
			slog.Info("SIGHUP received; triggering config reload")
			if err := v.ReadInConfig(); err != nil {
				slog.Warn("SIGHUP reload: read config failed", "error", err)
				continue
			}
			deliver(v, onChange)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// deliver reloads the effective configuration and reports env-pinned fields
// before handing it to the caller.
func deliver(v *viper.Viper, onChange func(*Config)) {
	fromFile, effective := reloadViper(v)
	if effective == nil {
		return
	}
	warnPinned(fromFile, effective)
	onChange(effective)
}

// reloadViper returns the configuration as written in the file and the
// effective one after environment overrides. The file copy is only used to
// detect fields that the environment pins; callers act on the effective value.
// Errors are logged and nil is returned so a bad reload is skipped instead of
// crashing the process.
func reloadViper(v *viper.Viper) (fromFile, effective *Config) {
	var fileCfg Config
	if err := v.Unmarshal(&fileCfg); err != nil {
		slog.Warn("config reload: unmarshal failed", "error", err)
		return nil, nil
	}
	effCfg := fileCfg
	if err := applyEnv(&effCfg); err != nil {
		slog.Warn("config reload: env override failed", "error", err)
		return &fileCfg, nil
	}
	return &fileCfg, &effCfg
}

// warnPinned names hot-reloadable fields whose file value was overridden by an
// environment variable. Without this the operator sees a successful reload and
// a value that never changes.
func warnPinned(fromFile, effective *Config) {
	if fromFile == nil {
		return
	}
	var pinned []string
	if fromFile.RateLimit != effective.RateLimit {
		pinned = append(pinned, "rate_limit")
	}
	if fromFile.Quota != effective.Quota {
		pinned = append(pinned, "quota")
	}
	if fromFile.Logging.Level != effective.Logging.Level {
		pinned = append(pinned, "logging.level")
	}
	if len(fromFile.Pricing.Models) != len(effective.Pricing.Models) || fromFile.Pricing.Currency != effective.Pricing.Currency {
		pinned = append(pinned, "pricing")
	}
	if len(pinned) > 0 {
		slog.Warn("config reload: file values shadowed by environment variables; keeping env values",
			"fields", pinned)
	}
}
