package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/spf13/viper"
)

const (
	defaultConfigPath   = "config.yaml"
	defaultSystemPrompt = "你是一个代码学习与项目分析助手。回答要准确、简洁，优先解释代码结构、关键设计和潜在风险；不确定时明确说明。"

	// Hard ceilings for the tool limits. Configuration may lower a limit but
	// never raise it past these; internal/tool enforces the same values.
	maxTerminalOutputChars  = 32000
	maxHTTPRequestBodyBytes = 1 << 20
	maxHTTPResponseBytes    = 8 << 20
	maxHTTPRedirects        = 30
)

// Config is the complete runtime configuration. Secrets are supplied through
// environment variables (usually loaded from .env); YAML holds the rest.
type Config struct {
	Server    ServerConfig    `mapstructure:"server"`
	SQLite    SQLiteConfig    `mapstructure:"sqlite"`
	DeepSeek  DeepSeekConfig  `mapstructure:"deepseek"`
	Workspace WorkspaceConfig `mapstructure:"workspace"`
	History   HistoryConfig   `mapstructure:"history"`
	Agent     AgentConfig     `mapstructure:"agent"`
	Tools     ToolsConfig     `mapstructure:"tools"`
	Logging   LoggingConfig   `mapstructure:"logging"`
}

type ServerConfig struct {
	Addr              string        `mapstructure:"addr"`
	ShutdownTimeout   time.Duration `mapstructure:"shutdown_timeout"`
	ReadHeaderTimeout time.Duration `mapstructure:"read_header_timeout"`
	ReadTimeout       time.Duration `mapstructure:"read_timeout"`
	WriteTimeout      time.Duration `mapstructure:"write_timeout"`
	IdleTimeout       time.Duration `mapstructure:"idle_timeout"`
	MaxBodyBytes      int64         `mapstructure:"max_body_bytes"`
	SSEHeartbeat      time.Duration `mapstructure:"sse_heartbeat"`
}

type SQLiteConfig struct {
	Path        string        `mapstructure:"path"`
	BusyTimeout time.Duration `mapstructure:"busy_timeout"`
}

type DeepSeekConfig struct {
	BaseURL string        `mapstructure:"base_url"`
	APIKey  string        `mapstructure:"api_key"`
	Model   string        `mapstructure:"model"`
	Timeout time.Duration `mapstructure:"timeout"`
}

type WorkspaceConfig struct {
	Root string `mapstructure:"root"`
}

type HistoryConfig struct {
	MaxMessages int `mapstructure:"max_messages"`
}

type AgentConfig struct {
	SystemPrompt              string `mapstructure:"system_prompt"`
	MaxIterations             int    `mapstructure:"max_iterations"`
	RepoAnalyzerMaxIterations int    `mapstructure:"repo_analyzer_max_iterations"`
	ProjectQAMaxIterations    int    `mapstructure:"project_qa_max_iterations"`
}

// ToolsConfig holds the read-only tool limits. Zero values use the built-in
// defaults; values above hard ceilings are rejected when tools are built.
type ToolsConfig struct {
	ScanMaxDepth            int   `mapstructure:"scan_max_depth"`
	ScanMaxEntries          int   `mapstructure:"scan_max_entries"`
	SearchMaxResults        int   `mapstructure:"search_max_results"`
	SearchMaxLineChars      int   `mapstructure:"search_max_line_chars"`
	SearchMaxFileBytes      int64 `mapstructure:"search_max_file_bytes"`
	ReadMaxFiles            int   `mapstructure:"read_max_files"`
	ReadMaxChars            int   `mapstructure:"read_max_chars"`
	TerminalTimeoutSeconds  int   `mapstructure:"terminal_timeout_seconds"`
	TerminalMaxOutputChars  int   `mapstructure:"terminal_max_output_chars"`
	HTTPTimeoutSeconds      int   `mapstructure:"http_timeout_seconds"`
	HTTPMaxRequestBodyBytes int64 `mapstructure:"http_max_request_body_bytes"`
	HTTPMaxResponseBytes    int64 `mapstructure:"http_max_response_bytes"`
	HTTPMaxRedirects        int   `mapstructure:"http_max_redirects"`
}

type LoggingConfig struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"`
}

// Load resolves configuration from defaults, an optional YAML file, and
// environment variables, in that order. .env is loaded first when present.
func Load() (*Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("load .env: %w", err)
	}

	path := strings.TrimSpace(os.Getenv("CONFIG_PATH"))
	explicit := path != ""
	if path == "" {
		path = defaultConfigPath
	}

	v := viper.New()
	setDefaults(v)
	v.SetConfigFile(path)

	if err := v.ReadInConfig(); err != nil {
		if explicit || !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read config %q: %w", path, err)
		}
		slog.Warn("config file not found; using defaults and environment", "path", path)
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	if err := applyEnv(&cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func setDefaults(v *viper.Viper) {
	v.SetDefault("server.addr", "127.0.0.1:8088")
	v.SetDefault("server.shutdown_timeout", 10*time.Second)
	v.SetDefault("server.read_header_timeout", 5*time.Second)
	v.SetDefault("server.read_timeout", 15*time.Second)
	v.SetDefault("server.write_timeout", 90*time.Second)
	v.SetDefault("server.idle_timeout", 60*time.Second)
	v.SetDefault("server.max_body_bytes", int64(1<<20))
	v.SetDefault("server.sse_heartbeat", 15*time.Second)
	v.SetDefault("sqlite.path", "./data/agent.db")
	v.SetDefault("sqlite.busy_timeout", 5*time.Second)
	v.SetDefault("deepseek.base_url", "https://api.deepseek.com/v1")
	v.SetDefault("deepseek.model", "deepseek-flash")
	v.SetDefault("deepseek.timeout", 60*time.Second)
	v.SetDefault("workspace.root", "./workspace")
	v.SetDefault("history.max_messages", 20)
	v.SetDefault("agent.system_prompt", defaultSystemPrompt)
	v.SetDefault("agent.max_iterations", 30)
	v.SetDefault("agent.repo_analyzer_max_iterations", 20)
	v.SetDefault("agent.project_qa_max_iterations", 10)
	v.SetDefault("tools.scan_max_depth", 8)
	v.SetDefault("tools.scan_max_entries", 350)
	v.SetDefault("tools.search_max_results", 80)
	v.SetDefault("tools.search_max_line_chars", 260)
	v.SetDefault("tools.search_max_file_bytes", int64(512<<10))
	v.SetDefault("tools.read_max_files", 10)
	v.SetDefault("tools.read_max_chars", 5000)
	v.SetDefault("tools.terminal_timeout_seconds", 10)
	v.SetDefault("tools.terminal_max_output_chars", 8000)
	v.SetDefault("tools.http_timeout_seconds", 15)
	v.SetDefault("tools.http_max_request_body_bytes", int64(64<<10))
	v.SetDefault("tools.http_max_response_bytes", int64(1<<20))
	v.SetDefault("tools.http_max_redirects", 10)
	v.SetDefault("logging.level", "info")
	v.SetDefault("logging.format", "json")
}

func applyEnv(cfg *Config) error {
	if value, ok := os.LookupEnv("DEEPSEEK_API_KEY"); ok {
		cfg.DeepSeek.APIKey = value
	}
	if value, ok := os.LookupEnv("DEEPSEEK_BASE_URL"); ok {
		cfg.DeepSeek.BaseURL = value
	}
	if value, ok := os.LookupEnv("DEEPSEEK_MODEL"); ok {
		cfg.DeepSeek.Model = value
	}
	if value, ok := os.LookupEnv("SERVER_ADDR"); ok {
		cfg.Server.Addr = value
	}
	if value, ok := os.LookupEnv("SQLITE_PATH"); ok {
		cfg.SQLite.Path = value
	}
	if value, ok := os.LookupEnv("WORKSPACE_ROOT"); ok {
		cfg.Workspace.Root = value
	}
	if value, ok := os.LookupEnv("LOG_LEVEL"); ok {
		cfg.Logging.Level = value
	}
	if value, ok := os.LookupEnv("LOG_FORMAT"); ok {
		cfg.Logging.Format = value
	}

	var err error
	if cfg.DeepSeek.Timeout, err = envDuration("DEEPSEEK_TIMEOUT", cfg.DeepSeek.Timeout); err != nil {
		return err
	}
	if cfg.Server.ShutdownTimeout, err = envDuration("SERVER_SHUTDOWN_TIMEOUT", cfg.Server.ShutdownTimeout); err != nil {
		return err
	}
	if cfg.Server.ReadHeaderTimeout, err = envDuration("SERVER_READ_HEADER_TIMEOUT", cfg.Server.ReadHeaderTimeout); err != nil {
		return err
	}
	if cfg.Server.ReadTimeout, err = envDuration("SERVER_READ_TIMEOUT", cfg.Server.ReadTimeout); err != nil {
		return err
	}
	if cfg.Server.WriteTimeout, err = envDuration("SERVER_WRITE_TIMEOUT", cfg.Server.WriteTimeout); err != nil {
		return err
	}
	if cfg.Server.IdleTimeout, err = envDuration("SERVER_IDLE_TIMEOUT", cfg.Server.IdleTimeout); err != nil {
		return err
	}
	if cfg.Server.MaxBodyBytes, err = envInt64("SERVER_MAX_BODY_BYTES", cfg.Server.MaxBodyBytes); err != nil {
		return err
	}
	if cfg.Server.SSEHeartbeat, err = envDuration("SERVER_SSE_HEARTBEAT", cfg.Server.SSEHeartbeat); err != nil {
		return err
	}
	if cfg.SQLite.BusyTimeout, err = envDuration("SQLITE_BUSY_TIMEOUT", cfg.SQLite.BusyTimeout); err != nil {
		return err
	}
	if cfg.Agent.MaxIterations, err = envInt("AGENT_MAX_ITERATIONS", cfg.Agent.MaxIterations); err != nil {
		return err
	}
	if cfg.Agent.RepoAnalyzerMaxIterations, err = envInt("AGENT_REPO_ANALYZER_MAX_ITERATIONS", cfg.Agent.RepoAnalyzerMaxIterations); err != nil {
		return err
	}
	if cfg.Agent.ProjectQAMaxIterations, err = envInt("AGENT_PROJECT_QA_MAX_ITERATIONS", cfg.Agent.ProjectQAMaxIterations); err != nil {
		return err
	}
	if cfg.History.MaxMessages, err = envInt("HISTORY_MAX_MESSAGES", cfg.History.MaxMessages); err != nil {
		return err
	}
	return nil
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func envInt(key string, fallback int) (int, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func envInt64(key string, fallback int64) (int64, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

// Validate rejects unsafe or unusable configuration at startup.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.DeepSeek.APIKey) == "" {
		return errors.New("deepseek api key is required; set DEEPSEEK_API_KEY")
	}
	if strings.TrimSpace(c.DeepSeek.Model) == "" {
		return errors.New("deepseek model is required; set DEEPSEEK_MODEL")
	}
	if strings.TrimSpace(c.DeepSeek.BaseURL) == "" {
		return errors.New("deepseek base url is required")
	}
	if c.DeepSeek.Timeout <= 0 {
		return errors.New("deepseek timeout must be positive")
	}
	if strings.TrimSpace(c.Server.Addr) == "" {
		return errors.New("server addr is required")
	}
	if c.Server.ShutdownTimeout <= 0 {
		return errors.New("server shutdown timeout must be positive")
	}
	if c.Server.ReadHeaderTimeout <= 0 {
		return errors.New("server read header timeout must be positive")
	}
	if c.Server.ReadTimeout <= 0 {
		return errors.New("server read timeout must be positive")
	}
	if c.Server.WriteTimeout <= 0 {
		return errors.New("server write timeout must be positive")
	}
	if c.Server.IdleTimeout <= 0 {
		return errors.New("server idle timeout must be positive")
	}
	if c.Server.MaxBodyBytes <= 0 {
		return errors.New("server max body bytes must be positive")
	}
	if c.Server.SSEHeartbeat <= 0 {
		return errors.New("server sse heartbeat must be positive")
	}
	if strings.TrimSpace(c.SQLite.Path) == "" {
		return errors.New("sqlite path is required")
	}
	if c.SQLite.BusyTimeout <= 0 {
		return errors.New("sqlite busy timeout must be positive")
	}
	root := strings.TrimSpace(c.Workspace.Root)
	if root == "" {
		return errors.New("workspace root is required")
	}
	if filepath.Clean(root) == string(filepath.Separator) {
		return fmt.Errorf("workspace root %q must not be the filesystem root", root)
	}
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return fmt.Errorf("workspace root %q: create: %w", root, err)
		}
		info, err = os.Stat(root)
	}
	if err != nil {
		return fmt.Errorf("workspace root %q: %w", root, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace root %q is not a directory", root)
	}
	if c.Agent.MaxIterations <= 0 {
		return errors.New("agent max_iterations must be positive")
	}
	if c.Agent.RepoAnalyzerMaxIterations <= 0 {
		return errors.New("agent repo_analyzer_max_iterations must be positive")
	}
	if c.Agent.ProjectQAMaxIterations <= 0 {
		return errors.New("agent project_qa_max_iterations must be positive")
	}
	if c.Tools.ScanMaxDepth <= 0 {
		return errors.New("tools scan_max_depth must be positive")
	}
	if c.Tools.ScanMaxEntries <= 0 {
		return errors.New("tools scan_max_entries must be positive")
	}
	if c.Tools.SearchMaxResults <= 0 {
		return errors.New("tools search_max_results must be positive")
	}
	if c.Tools.SearchMaxLineChars <= 0 {
		return errors.New("tools search_max_line_chars must be positive")
	}
	if c.Tools.SearchMaxFileBytes <= 0 {
		return errors.New("tools search_max_file_bytes must be positive")
	}
	if c.Tools.ReadMaxFiles <= 0 {
		return errors.New("tools read_max_files must be positive")
	}
	if c.Tools.ReadMaxChars <= 0 {
		return errors.New("tools read_max_chars must be positive")
	}
	if c.Tools.TerminalTimeoutSeconds <= 0 || c.Tools.TerminalTimeoutSeconds > 60 {
		return errors.New("tools terminal_timeout_seconds must be between 1 and 60")
	}
	if c.Tools.HTTPTimeoutSeconds <= 0 || c.Tools.HTTPTimeoutSeconds > 60 {
		return errors.New("tools http_timeout_seconds must be between 1 and 60")
	}
	if c.Tools.TerminalMaxOutputChars <= 0 || c.Tools.TerminalMaxOutputChars > maxTerminalOutputChars {
		return fmt.Errorf("tools terminal_max_output_chars must be between 1 and %d", maxTerminalOutputChars)
	}
	if c.Tools.HTTPMaxRequestBodyBytes <= 0 || c.Tools.HTTPMaxRequestBodyBytes > maxHTTPRequestBodyBytes {
		return fmt.Errorf("tools http_max_request_body_bytes must be between 1 and %d", maxHTTPRequestBodyBytes)
	}
	if c.Tools.HTTPMaxResponseBytes <= 0 || c.Tools.HTTPMaxResponseBytes > maxHTTPResponseBytes {
		return fmt.Errorf("tools http_max_response_bytes must be between 1 and %d", maxHTTPResponseBytes)
	}
	if c.Tools.HTTPMaxRedirects <= 0 || c.Tools.HTTPMaxRedirects > maxHTTPRedirects {
		return fmt.Errorf("tools http_max_redirects must be between 1 and %d", maxHTTPRedirects)
	}
	if c.History.MaxMessages < 0 {
		return errors.New("history max_messages must not be negative")
	}
	if _, err := ParseLogLevel(c.Logging.Level); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(c.Logging.Format)) {
	case "text", "json":
	default:
		return fmt.Errorf("logging format %q must be text or json", c.Logging.Format)
	}
	return nil
}

// ParseLogLevel converts a configured level into a slog level.
func ParseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("logging level %q must be debug, info, warn, or error", raw)
	}
}
