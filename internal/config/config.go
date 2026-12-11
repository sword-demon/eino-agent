package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"eino-agent/internal/auth"
	"eino-agent/internal/egress"
	"eino-agent/internal/telemetry"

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
	Auth      AuthConfig      `mapstructure:"auth"`
	RateLimit RateLimitConfig `mapstructure:"rate_limit"`
	Quota     QuotaConfig     `mapstructure:"quota"`
	CORS      CORSConfig      `mapstructure:"cors"`
	SQLite    SQLiteConfig    `mapstructure:"sqlite"`
	DeepSeek  DeepSeekConfig  `mapstructure:"deepseek"`
	Embedding EmbeddingConfig `mapstructure:"embedding"`
	MCP       MCPConfig       `mapstructure:"mcp"`
	Workspace WorkspaceConfig `mapstructure:"workspace"`
	History   HistoryConfig   `mapstructure:"history"`
	Agent     AgentConfig     `mapstructure:"agent"`
	Tools     ToolsConfig     `mapstructure:"tools"`
	Telemetry TelemetryConfig `mapstructure:"telemetry"`
	Pricing   PricingConfig   `mapstructure:"pricing"`
	Logging   LoggingConfig   `mapstructure:"logging"`
	Router    RouterConfig    `mapstructure:"router"`
	Harness   HarnessConfig   `mapstructure:"harness"`
	Guard     GuardConfig     `mapstructure:"guard"`
}

// EmbeddingConfig configures the optional embedding backend used by RAG.
// It must be an OpenAI-compatible /embeddings endpoint; without api_key RAG
// degrades to pure BM25 (explicit, logged — not silent).
type EmbeddingConfig struct {
	BaseURL   string `mapstructure:"base_url"`
	APIKey    string `mapstructure:"api_key"`
	Model     string `mapstructure:"model"`
	BatchSize int    `mapstructure:"batch_size"`
}

// MCPConfig declares external MCP servers whose tools are bridged into the
// agents. An absent or empty section keeps the feature off entirely.
type MCPConfig struct {
	Servers []MCPServerConfig `mapstructure:"servers"`
}

// MCPServerConfig is one external MCP server. Transport selects how the
// client reaches it: stdio spawns Command as a child process; http connects
// to a streamable HTTP endpoint at URL. Enabled is *bool because absent must
// mean true (declaring a server means wanting it); viper's bool zero value
// cannot tell "absent" from "false".
type MCPServerConfig struct {
	Name      string   `mapstructure:"name"`
	Transport string   `mapstructure:"transport"` // stdio | http
	Command   string   `mapstructure:"command"`   // stdio only
	Args      []string `mapstructure:"args"`      // stdio only
	Env       []string `mapstructure:"env"`       // stdio only; KEY=VALUE pairs for the child process
	URL       string   `mapstructure:"url"`       // http only
	Tools     []string `mapstructure:"tools"`     // optional whitelist; empty = all
	Enabled   *bool    `mapstructure:"enabled"`
}

// IsEnabled reports whether the server should be connected. Absent enabled
// defaults to true.
func (s MCPServerConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// TelemetryConfig configures tracing, metrics and retention. Observability is
// always on; RetentionDays is the data-volume control.
type TelemetryConfig struct {
	ServiceName       string `mapstructure:"service_name"`
	RetentionDays     int    `mapstructure:"retention_days"`
	OTLPTraceEndpoint string `mapstructure:"otlp_trace_endpoint"`
}

// PricingConfig declares per-model token prices used to turn usage into cost.
// An empty Models list leaves every call unpriced.
type PricingConfig struct {
	Currency string       `mapstructure:"currency"`
	Version  string       `mapstructure:"version"`
	Models   []ModelPrice `mapstructure:"models"`
}

// ModelPrice is one model's price in yuan per million tokens.
type ModelPrice struct {
	Name           string  `mapstructure:"name"`
	InputCacheHit  float64 `mapstructure:"input_cache_hit"`
	InputCacheMiss float64 `mapstructure:"input_cache_miss"`
	Output         float64 `mapstructure:"output"`
}

// AuthConfig turns on bearer-token authentication. Tokens are issued outside
// this service; only the shared HS256 secret lives here. With Enabled false the
// API keeps the single-user demo behavior.
type AuthConfig struct {
	Enabled   bool   `mapstructure:"enabled"`
	JWTSecret string `mapstructure:"jwt_secret"`
}

// RateLimitConfig configures the token buckets in front of the API: one per
// client IP (always on) and, once authentication is enabled, one per user.
type RateLimitConfig struct {
	Enabled bool    `mapstructure:"enabled"`
	RPS     float64 `mapstructure:"rps"`
	Burst   int     `mapstructure:"burst"`
	// UserRPS and UserBurst size the per-user bucket. Zero inherits RPS/Burst
	// field by field, so both layers run at the same rate by default; the
	// values only take effect when authentication is enabled.
	UserRPS   float64 `mapstructure:"user_rps"`
	UserBurst int     `mapstructure:"user_burst"`
}

// QuotaConfig caps accumulated token and cost usage per period. Usage is read
// from the model_calls ledger, so a quota limit of zero means "no limit on
// this dimension"; a disabled quota ignores the limits entirely.
type QuotaConfig struct {
	Enabled         bool   `mapstructure:"enabled"`
	TokenLimit      int64  `mapstructure:"token_limit"`
	CostLimitMicros int64  `mapstructure:"cost_limit_micros"`
	Period          string `mapstructure:"period"`
}

// CORSConfig lists the browser origins allowed to call the API. An empty list
// disables CORS headers entirely.
type CORSConfig struct {
	AllowedOrigins   []string      `mapstructure:"allowed_origins"`
	AllowCredentials bool          `mapstructure:"allow_credentials"`
	MaxAge           time.Duration `mapstructure:"max_age"`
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
	// MaxRetries is the number of model retries after the first attempt; 0
	// disables the retry wrapper entirely.
	MaxRetries int `mapstructure:"max_retries"`
	// FallbackModel enables failover when non-empty. The fallback reuses the
	// main base_url/api_key unless the two overrides below are set.
	FallbackModel   string `mapstructure:"fallback_model"`
	FallbackBaseURL string `mapstructure:"fallback_base_url"`
	FallbackAPIKey  string `mapstructure:"fallback_api_key"`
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
	DBReportMaxIterations     int    `mapstructure:"db_report_max_iterations"`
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
	// HTTPAllowedHosts is an optional outbound host allowlist. Exact hosts and
	// "*.example.com" wildcards are supported; an empty list allows any public
	// host (SSRF address checks still apply).
	HTTPAllowedHosts []string `mapstructure:"http_allowed_hosts"`
}

type LoggingConfig struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"`
}

// RouterConfig enables the event router (the front desk: channels in, tasks
// dispatched to workers out). It is off by default; while disabled nothing is
// wired and the service behaves exactly as without the feature.
//
// Every channel secret is required for its channel to accept deliveries at all:
// an unconfigured secret rejects rather than accepts, so enabling the router
// without secrets cannot expose an open webhook.
type RouterConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	MaxParallel int    `mapstructure:"max_parallel"`
	MaxAttempts int    `mapstructure:"max_attempts"`
	IMSecret    string `mapstructure:"im_secret"`
	// GitHubSecret verifies X-Hub-Signature-256; GitHubSecret must match the
	// webhook secret configured on the repository.
	GitHubSecret string `mapstructure:"github_secret"`
	EmailSecret  string `mapstructure:"email_secret"`
	// NotifyURL, when set, receives a POST per finished task so results can be
	// pushed back to the channel that raised the event.
	NotifyURL string `mapstructure:"notify_url"`
	// FilterEnabled turns on the first-stage screen that drops noise before the
	// router spends a decision on it. On by default: without it every "+1" costs
	// a model call once the router is model-backed.
	FilterEnabled bool `mapstructure:"filter_enabled"`
	// MentionNames are the handles that address this agent ("@"+name). A mention
	// raises confidence; it is not required, because reacting to unaddressed
	// signals (a red build) is the point of the event kernel.
	MentionNames []string `mapstructure:"mention_names"`
	// EvidenceGateEnabled turns on the rule-based evidence check that refuses a
	// defect report with no stack trace, log line, request id or repro steps.
	EvidenceGateEnabled bool `mapstructure:"evidence_gate_enabled"`
	// CascadeThreshold is the reproducibility confidence at or above which a
	// gated report skips the expensive path (0..1, default 0.75).
	CascadeThreshold float64 `mapstructure:"cascade_threshold"`
	// SemanticCacheEnabled turns on the embedding-similarity result cache. It
	// needs an embedding backend and costs one embedding call per event, so it is
	// off unless the deployment has measured that it pays.
	SemanticCacheEnabled bool `mapstructure:"semantic_cache_enabled"`
	// CacheSimilarity is the cosine threshold for a cache hit (0..1, default
	// 0.95). Lower values reuse more and risk serving a near-miss answer.
	CacheSimilarity float64 `mapstructure:"cache_similarity"`
	// CacheTTLHours bounds how long a cached result stays usable (default 24).
	CacheTTLHours int `mapstructure:"cache_ttl_hours"`
	// CacheMaxEntries bounds the cache size (default 512).
	CacheMaxEntries int `mapstructure:"cache_max_entries"`
	// IntakeWorkers is how many accepted events are processed at once, off the
	// request path (default 4).
	IntakeWorkers int `mapstructure:"intake_workers"`
	// IntakeQueueSize bounds the pending queue (default 256). A full queue answers
	// 503 so the sender retries instead of the event being dropped.
	IntakeQueueSize int `mapstructure:"intake_queue_size"`
	// IntakeTimeoutSeconds bounds one queued decision (default 120).
	IntakeTimeoutSeconds int `mapstructure:"intake_timeout_seconds"`
	// IntakeDrainTimeoutSeconds bounds how long shutdown waits for queued work
	// (default 5). Shutdown is bounded by this number, not by the slowest backend
	// call.
	IntakeDrainTimeoutSeconds int `mapstructure:"intake_drain_timeout_seconds"`
	// JobMaxEntries and JobTTLHours bound the job status ledger
	// (default 4096 entries, 24h).
	JobMaxEntries int `mapstructure:"job_max_entries"`
	JobTTLHours   int `mapstructure:"job_ttl_hours"`
	// DedupeByteTTLSeconds is the transport-duplicate window: the same bytes from
	// the same source and session within it are short-circuited without a model
	// call (default 300).
	DedupeByteTTLSeconds int `mapstructure:"dedupe_byte_ttl_seconds"`
	// DedupeFilteredTTLSeconds is the verdict window: content already judged noise
	// is not re-triaged. Must outlive the transport window (default 86400).
	DedupeFilteredTTLSeconds int `mapstructure:"dedupe_filtered_ttl_seconds"`
	// DedupeMaxEntries bounds both fingerprint tables (default 8192).
	DedupeMaxEntries int `mapstructure:"dedupe_max_entries"`
	// SemanticDedupeEnabled turns on the embedding-based duplicate layer: the same
	// request phrased differently is caught before the triage (default false; it
	// costs one embedding per surviving event).
	SemanticDedupeEnabled bool `mapstructure:"semantic_dedupe_enabled"`
	// SemanticDedupeTTLSeconds and SemanticDedupeSimilarity configure that layer
	// (default 1h, 0.97).
	SemanticDedupeTTLSeconds int     `mapstructure:"semantic_dedupe_ttl_seconds"`
	SemanticDedupeSimilarity float64 `mapstructure:"semantic_dedupe_similarity"`
	// TriageBudgetTokens is the per-window token budget for the model triage. Zero
	// disables the breaker (default 0).
	TriageBudgetTokens int64 `mapstructure:"triage_budget_tokens"`
	// TriageWindowMinutes is the accounting window (default 60).
	TriageWindowMinutes int `mapstructure:"triage_window_minutes"`
	// TriageSoftRatio degrades the triage to rules at this consumed fraction
	// (default 0.8); TriageHardRatio limits processing to whitelisted sources at
	// this one (default 1.0).
	TriageSoftRatio float64 `mapstructure:"triage_soft_ratio"`
	TriageHardRatio float64 `mapstructure:"triage_hard_ratio"`
	// TriageCostPerCall is the token estimate charged per triage call
	// (default 800). Gating happens before the call, so an estimate is all a
	// decision can be based on.
	TriageCostPerCall int64 `mapstructure:"triage_cost_per_call"`
	// TriageWhitelist holds channel names, actor identities or "channel:actor"
	// pairs that survive the hard threshold.
	TriageWhitelist []string `mapstructure:"triage_whitelist"`
}

// GuardConfig holds the hard constraints: the permission fence, the sandbox profile and
// the per-session budget cap. None of them can be overridden by a task.
type GuardConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// SandboxIsolation is the execution boundary ("container", "microvm", "process").
	// An empty value takes the built-in container profile.
	SandboxIsolation string `mapstructure:"sandbox_isolation"`
	// SandboxNetwork allows outbound traffic inside the sandbox; the egress allowlist
	// still applies.
	SandboxNetwork bool `mapstructure:"sandbox_network"`
	// SandboxWriteRoots are the only writable paths inside the sandbox.
	SandboxWriteRoots []string `mapstructure:"sandbox_write_roots"`
	// SandboxReadOnlyBinds are host paths mounted read-only.
	SandboxReadOnlyBinds []string `mapstructure:"sandbox_read_only_binds"`
	// SessionTokenCap and SessionCostCapMicros are the hard per-session ceilings. A
	// zero value disables that dimension. Exceeding either aborts the session; there is
	// no degraded mode.
	SessionTokenCap      int64 `mapstructure:"session_token_cap"`
	SessionCostCapMicros int64 `mapstructure:"session_cost_cap_micros"`
	// FenceTTLMinutes bounds how long a permission grant lives (default 60).
	FenceTTLMinutes int `mapstructure:"fence_ttl_minutes"`
}

// HarnessConfig turns on storage-compute separation, long-horizon memory and the
// external watchdog. Off by default: none of it is needed for an interactive service.
type HarnessConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// StateDB, when set, is a SQLite file used as the shared state store: several
	// harness instances point at one file, which is what makes them interchangeable.
	// It takes precedence over StateDir.
	StateDB string `mapstructure:"state_db"`
	// StateDir is where per-session state lives. It is the only durable state the
	// harness has; pointing it at a shared volume is what makes the harness
	// stateless across instances.
	StateDir string `mapstructure:"state_dir"`
	// DeviceID is this instance's execution target identity. An empty value means
	// "this process is the only device".
	DeviceID string `mapstructure:"device_id"`
	// WatchdogIntervalSeconds is the health-check period (default 30).
	WatchdogIntervalSeconds int `mapstructure:"watchdog_interval_seconds"`
	// WatchdogStallSeconds is how long a session may go without progress before the
	// watchdog acts (default 600).
	WatchdogStallSeconds int `mapstructure:"watchdog_stall_seconds"`
	// WatchdogMaxRecoveries bounds rescue attempts per session before escalation
	// (default 3).
	WatchdogMaxRecoveries int `mapstructure:"watchdog_max_recoveries"`
}

// Load resolves configuration from defaults, an optional YAML file, and
// environment variables, in that order. .env is loaded first when present.
// The full runtime configuration is validated.
func Load() (*Config, error) {
	return load((*Config).Validate)
}

// LoadStorage resolves the same configuration but skips the runtime validation
// (model key, server timeouts, tool limits). It is meant for tools that only
// touch the database — cmd/tokenctl needs sqlite.path and nothing else — so a
// host without a model key can still revoke tokens. Only the storage-side
// requirement is checked here; store.Open validates the busy timeout.
func LoadStorage() (*Config, error) {
	return load(func(c *Config) error {
		if strings.TrimSpace(c.SQLite.Path) == "" {
			return errors.New("sqlite path is required")
		}
		return nil
	})
}

func load(validate func(*Config) error) (*Config, error) {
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
	if err := validate(&cfg); err != nil {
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
	v.SetDefault("auth.enabled", false)
	v.SetDefault("auth.jwt_secret", "")
	v.SetDefault("rate_limit.enabled", true)
	v.SetDefault("rate_limit.rps", 20.0)
	v.SetDefault("rate_limit.burst", 40)
	v.SetDefault("rate_limit.user_rps", 0.0)
	v.SetDefault("rate_limit.user_burst", 0)
	v.SetDefault("quota.enabled", false)
	v.SetDefault("quota.token_limit", 0)
	v.SetDefault("quota.cost_limit_micros", 0)
	v.SetDefault("quota.period", "none")
	v.SetDefault("cors.allowed_origins", []string{})
	v.SetDefault("cors.allow_credentials", false)
	v.SetDefault("cors.max_age", 12*time.Hour)
	v.SetDefault("sqlite.path", "./data/agent.db")
	v.SetDefault("sqlite.busy_timeout", 5*time.Second)
	v.SetDefault("deepseek.base_url", "https://api.deepseek.com/v1")
	v.SetDefault("deepseek.model", "deepseek-flash")
	v.SetDefault("deepseek.timeout", 60*time.Second)
	v.SetDefault("deepseek.max_retries", 2)
	v.SetDefault("deepseek.fallback_model", "")
	v.SetDefault("deepseek.fallback_base_url", "")
	v.SetDefault("deepseek.fallback_api_key", "")
	// DeepSeek itself has no embedding API; the default points at a common
	// OpenAI-compatible provider so a key is the only required step.
	v.SetDefault("embedding.base_url", "https://api.siliconflow.cn/v1")
	v.SetDefault("embedding.api_key", "")
	v.SetDefault("embedding.model", "")
	v.SetDefault("embedding.batch_size", 16)
	v.SetDefault("workspace.root", "./workspace")
	v.SetDefault("history.max_messages", 20)
	v.SetDefault("agent.system_prompt", defaultSystemPrompt)
	v.SetDefault("agent.max_iterations", 30)
	v.SetDefault("agent.repo_analyzer_max_iterations", 20)
	v.SetDefault("agent.project_qa_max_iterations", 10)
	v.SetDefault("agent.db_report_max_iterations", 10)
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
	v.SetDefault("tools.http_allowed_hosts", []string{})
	v.SetDefault("telemetry.service_name", "eino-agent")
	v.SetDefault("telemetry.retention_days", 30)
	v.SetDefault("telemetry.otlp_trace_endpoint", "")
	v.SetDefault("pricing.currency", "CNY")
	v.SetDefault("router.enabled", false)
	v.SetDefault("router.max_parallel", 4)
	v.SetDefault("router.max_attempts", 3)
	v.SetDefault("router.im_secret", "")
	v.SetDefault("router.github_secret", "")
	v.SetDefault("router.email_secret", "")
	v.SetDefault("router.notify_url", "")
	v.SetDefault("router.filter_enabled", true)
	v.SetDefault("router.mention_names", []string{})
	v.SetDefault("router.evidence_gate_enabled", true)
	v.SetDefault("router.cascade_threshold", 0.75)
	v.SetDefault("router.semantic_cache_enabled", false)
	v.SetDefault("router.cache_similarity", 0.95)
	v.SetDefault("router.cache_ttl_hours", 24)
	v.SetDefault("router.cache_max_entries", 512)
	v.SetDefault("router.intake_workers", 4)
	v.SetDefault("router.intake_queue_size", 256)
	v.SetDefault("router.intake_timeout_seconds", 120)
	v.SetDefault("router.intake_drain_timeout_seconds", 5)
	v.SetDefault("router.job_max_entries", 4096)
	v.SetDefault("router.job_ttl_hours", 24)
	v.SetDefault("router.dedupe_byte_ttl_seconds", 300)
	v.SetDefault("router.dedupe_filtered_ttl_seconds", 86400)
	v.SetDefault("router.dedupe_max_entries", 8192)
	v.SetDefault("router.semantic_dedupe_enabled", false)
	v.SetDefault("router.semantic_dedupe_ttl_seconds", 3600)
	v.SetDefault("router.semantic_dedupe_similarity", 0.97)
	v.SetDefault("router.triage_budget_tokens", 0)
	v.SetDefault("router.triage_window_minutes", 60)
	v.SetDefault("router.triage_soft_ratio", 0.8)
	v.SetDefault("router.triage_hard_ratio", 1.0)
	v.SetDefault("router.triage_cost_per_call", 800)
	v.SetDefault("router.triage_whitelist", []string{})
	v.SetDefault("harness.enabled", false)
	v.SetDefault("harness.state_db", "")
	v.SetDefault("harness.state_dir", "data/harness")
	v.SetDefault("harness.device_id", "")
	v.SetDefault("harness.watchdog_interval_seconds", 30)
	v.SetDefault("harness.watchdog_stall_seconds", 600)
	v.SetDefault("harness.watchdog_max_recoveries", 3)
	v.SetDefault("guard.enabled", true)
	v.SetDefault("guard.sandbox_isolation", "container")
	v.SetDefault("guard.sandbox_network", false)
	v.SetDefault("guard.sandbox_write_roots", []string{"/workspace"})
	v.SetDefault("guard.sandbox_read_only_binds", []string{})
	v.SetDefault("guard.session_token_cap", 0)
	v.SetDefault("guard.session_cost_cap_micros", 0)
	v.SetDefault("guard.fence_ttl_minutes", 60)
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
	if value, ok := os.LookupEnv("DEEPSEEK_FALLBACK_MODEL"); ok {
		cfg.DeepSeek.FallbackModel = value
	}
	if value, ok := os.LookupEnv("DEEPSEEK_FALLBACK_BASE_URL"); ok {
		cfg.DeepSeek.FallbackBaseURL = value
	}
	if value, ok := os.LookupEnv("DEEPSEEK_FALLBACK_API_KEY"); ok {
		cfg.DeepSeek.FallbackAPIKey = value
	}
	if value, ok := os.LookupEnv("EMBEDDING_API_KEY"); ok {
		cfg.Embedding.APIKey = value
	}
	if value, ok := os.LookupEnv("EMBEDDING_BASE_URL"); ok {
		cfg.Embedding.BaseURL = value
	}
	if value, ok := os.LookupEnv("EMBEDDING_MODEL"); ok {
		cfg.Embedding.Model = value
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
	if value, ok := os.LookupEnv("AUTH_JWT_SECRET"); ok {
		cfg.Auth.JWTSecret = value
	}
	if value, ok := os.LookupEnv("CORS_ALLOWED_ORIGINS"); ok {
		cfg.CORS.AllowedOrigins = splitList(value)
	}
	if value, ok := os.LookupEnv("HTTP_ALLOWED_HOSTS"); ok {
		cfg.Tools.HTTPAllowedHosts = splitList(value)
	}
	// Router secrets arrive through the environment like every other secret;
	// the YAML file stays free of them.
	if value, ok := os.LookupEnv("ROUTER_IM_SECRET"); ok {
		cfg.Router.IMSecret = value
	}
	if value, ok := os.LookupEnv("ROUTER_GITHUB_SECRET"); ok {
		cfg.Router.GitHubSecret = value
	}
	if value, ok := os.LookupEnv("ROUTER_EMAIL_SECRET"); ok {
		cfg.Router.EmailSecret = value
	}
	if value, ok := os.LookupEnv("ROUTER_NOTIFY_URL"); ok {
		cfg.Router.NotifyURL = value
	}
	if value, ok := os.LookupEnv("ROUTER_MENTION_NAMES"); ok {
		cfg.Router.MentionNames = splitList(value)
	}

	var err error
	if cfg.Auth.Enabled, err = envBool("AUTH_ENABLED", cfg.Auth.Enabled); err != nil {
		return err
	}
	if cfg.Router.Enabled, err = envBool("ROUTER_ENABLED", cfg.Router.Enabled); err != nil {
		return err
	}
	if cfg.Router.MaxParallel, err = envInt("ROUTER_MAX_PARALLEL", cfg.Router.MaxParallel); err != nil {
		return err
	}
	if cfg.Router.MaxAttempts, err = envInt("ROUTER_MAX_ATTEMPTS", cfg.Router.MaxAttempts); err != nil {
		return err
	}
	if cfg.Router.FilterEnabled, err = envBool("ROUTER_FILTER_ENABLED", cfg.Router.FilterEnabled); err != nil {
		return err
	}
	if cfg.Router.EvidenceGateEnabled, err = envBool("ROUTER_EVIDENCE_GATE_ENABLED", cfg.Router.EvidenceGateEnabled); err != nil {
		return err
	}
	if cfg.Router.SemanticCacheEnabled, err = envBool("ROUTER_SEMANTIC_CACHE_ENABLED", cfg.Router.SemanticCacheEnabled); err != nil {
		return err
	}
	if cfg.Router.CascadeThreshold, err = envFloat("ROUTER_CASCADE_THRESHOLD", cfg.Router.CascadeThreshold); err != nil {
		return err
	}
	if cfg.Router.CacheSimilarity, err = envFloat("ROUTER_CACHE_SIMILARITY", cfg.Router.CacheSimilarity); err != nil {
		return err
	}
	if cfg.Router.CacheTTLHours, err = envInt("ROUTER_CACHE_TTL_HOURS", cfg.Router.CacheTTLHours); err != nil {
		return err
	}
	if cfg.Router.CacheMaxEntries, err = envInt("ROUTER_CACHE_MAX_ENTRIES", cfg.Router.CacheMaxEntries); err != nil {
		return err
	}
	if cfg.Router.IntakeWorkers, err = envInt("ROUTER_INTAKE_WORKERS", cfg.Router.IntakeWorkers); err != nil {
		return err
	}
	if cfg.Router.IntakeQueueSize, err = envInt("ROUTER_INTAKE_QUEUE_SIZE", cfg.Router.IntakeQueueSize); err != nil {
		return err
	}
	if cfg.Router.IntakeTimeoutSeconds, err = envInt("ROUTER_INTAKE_TIMEOUT_SECONDS", cfg.Router.IntakeTimeoutSeconds); err != nil {
		return err
	}
	if cfg.Router.IntakeDrainTimeoutSeconds, err = envInt("ROUTER_INTAKE_DRAIN_TIMEOUT_SECONDS", cfg.Router.IntakeDrainTimeoutSeconds); err != nil {
		return err
	}
	if cfg.Router.JobMaxEntries, err = envInt("ROUTER_JOB_MAX_ENTRIES", cfg.Router.JobMaxEntries); err != nil {
		return err
	}
	if cfg.Router.JobTTLHours, err = envInt("ROUTER_JOB_TTL_HOURS", cfg.Router.JobTTLHours); err != nil {
		return err
	}
	if cfg.Router.DedupeByteTTLSeconds, err = envInt("ROUTER_DEDUPE_BYTE_TTL_SECONDS", cfg.Router.DedupeByteTTLSeconds); err != nil {
		return err
	}
	if cfg.Router.DedupeFilteredTTLSeconds, err = envInt("ROUTER_DEDUPE_FILTERED_TTL_SECONDS", cfg.Router.DedupeFilteredTTLSeconds); err != nil {
		return err
	}
	if cfg.Router.SemanticDedupeEnabled, err = envBool("ROUTER_SEMANTIC_DEDUPE_ENABLED", cfg.Router.SemanticDedupeEnabled); err != nil {
		return err
	}
	if cfg.Router.TriageBudgetTokens, err = envInt64("ROUTER_TRIAGE_BUDGET_TOKENS", cfg.Router.TriageBudgetTokens); err != nil {
		return err
	}
	if cfg.Router.TriageSoftRatio, err = envFloat("ROUTER_TRIAGE_SOFT_RATIO", cfg.Router.TriageSoftRatio); err != nil {
		return err
	}
	if cfg.Router.TriageHardRatio, err = envFloat("ROUTER_TRIAGE_HARD_RATIO", cfg.Router.TriageHardRatio); err != nil {
		return err
	}
	if cfg.Harness.Enabled, err = envBool("HARNESS_ENABLED", cfg.Harness.Enabled); err != nil {
		return err
	}
	if value, ok := os.LookupEnv("HARNESS_STATE_DIR"); ok {
		cfg.Harness.StateDir = value
	}
	if value, ok := os.LookupEnv("HARNESS_STATE_DB"); ok {
		cfg.Harness.StateDB = value
	}
	if value, ok := os.LookupEnv("HARNESS_DEVICE_ID"); ok {
		cfg.Harness.DeviceID = value
	}
	if cfg.Harness.WatchdogIntervalSeconds, err = envInt("HARNESS_WATCHDOG_INTERVAL_SECONDS", cfg.Harness.WatchdogIntervalSeconds); err != nil {
		return err
	}
	if cfg.Harness.WatchdogStallSeconds, err = envInt("HARNESS_WATCHDOG_STALL_SECONDS", cfg.Harness.WatchdogStallSeconds); err != nil {
		return err
	}
	if cfg.Harness.WatchdogMaxRecoveries, err = envInt("HARNESS_WATCHDOG_MAX_RECOVERIES", cfg.Harness.WatchdogMaxRecoveries); err != nil {
		return err
	}
	if cfg.Guard.Enabled, err = envBool("GUARD_ENABLED", cfg.Guard.Enabled); err != nil {
		return err
	}
	if value, ok := os.LookupEnv("GUARD_SANDBOX_ISOLATION"); ok {
		cfg.Guard.SandboxIsolation = value
	}
	if cfg.Guard.SandboxNetwork, err = envBool("GUARD_SANDBOX_NETWORK", cfg.Guard.SandboxNetwork); err != nil {
		return err
	}
	if cfg.Guard.SessionTokenCap, err = envInt64("GUARD_SESSION_TOKEN_CAP", cfg.Guard.SessionTokenCap); err != nil {
		return err
	}
	if cfg.Guard.SessionCostCapMicros, err = envInt64("GUARD_SESSION_COST_CAP_MICROS", cfg.Guard.SessionCostCapMicros); err != nil {
		return err
	}
	if cfg.RateLimit.Enabled, err = envBool("RATE_LIMIT_ENABLED", cfg.RateLimit.Enabled); err != nil {
		return err
	}
	if cfg.RateLimit.RPS, err = envFloat("RATE_LIMIT_RPS", cfg.RateLimit.RPS); err != nil {
		return err
	}
	if cfg.RateLimit.Burst, err = envInt("RATE_LIMIT_BURST", cfg.RateLimit.Burst); err != nil {
		return err
	}
	if cfg.RateLimit.UserRPS, err = envFloat("RATE_LIMIT_USER_RPS", cfg.RateLimit.UserRPS); err != nil {
		return err
	}
	if cfg.RateLimit.UserBurst, err = envInt("RATE_LIMIT_USER_BURST", cfg.RateLimit.UserBurst); err != nil {
		return err
	}
	// A negative bucket is meaningless. The check hangs off the same switch as
	// the YAML validation in validateRateLimit, so an enabled limiter rejects
	// either source and a disabled one stays inert. Naming the variable when it
	// came from the environment keeps the failing input obvious; YAML values are
	// named by validateRateLimit.
	if cfg.RateLimit.Enabled {
		if _, set := os.LookupEnv("RATE_LIMIT_USER_RPS"); set && cfg.RateLimit.UserRPS < 0 {
			return errors.New("RATE_LIMIT_USER_RPS must not be negative")
		}
		if _, set := os.LookupEnv("RATE_LIMIT_USER_BURST"); set && cfg.RateLimit.UserBurst < 0 {
			return errors.New("RATE_LIMIT_USER_BURST must not be negative")
		}
	}
	if cfg.Quota.Enabled, err = envBool("QUOTA_ENABLED", cfg.Quota.Enabled); err != nil {
		return err
	}
	if cfg.Quota.TokenLimit, err = envInt64("QUOTA_TOKEN_LIMIT", cfg.Quota.TokenLimit); err != nil {
		return err
	}
	if cfg.Quota.CostLimitMicros, err = envInt64("QUOTA_COST_LIMIT_MICROS", cfg.Quota.CostLimitMicros); err != nil {
		return err
	}
	if value, ok := os.LookupEnv("QUOTA_PERIOD"); ok {
		cfg.Quota.Period = value
	}
	if cfg.CORS.AllowCredentials, err = envBool("CORS_ALLOW_CREDENTIALS", cfg.CORS.AllowCredentials); err != nil {
		return err
	}
	if cfg.CORS.MaxAge, err = envDuration("CORS_MAX_AGE", cfg.CORS.MaxAge); err != nil {
		return err
	}
	if cfg.DeepSeek.Timeout, err = envDuration("DEEPSEEK_TIMEOUT", cfg.DeepSeek.Timeout); err != nil {
		return err
	}
	if cfg.DeepSeek.MaxRetries, err = envInt("DEEPSEEK_MAX_RETRIES", cfg.DeepSeek.MaxRetries); err != nil {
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
	if cfg.Agent.DBReportMaxIterations, err = envInt("AGENT_DB_REPORT_MAX_ITERATIONS", cfg.Agent.DBReportMaxIterations); err != nil {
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

func envFloat(key string, fallback float64) (float64, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func envBool(key string, fallback bool) (bool, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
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
	if c.DeepSeek.MaxRetries < 0 {
		return errors.New("deepseek max_retries must not be negative")
	}
	// A fallback base URL without a key would silently reuse the main key
	// against a different provider. Only checked while failover is enabled:
	// a stray fallback URL with no model is inert, not a misconfiguration.
	if strings.TrimSpace(c.DeepSeek.FallbackModel) != "" &&
		strings.TrimSpace(c.DeepSeek.FallbackBaseURL) != "" &&
		strings.TrimSpace(c.DeepSeek.FallbackAPIKey) == "" {
		return errors.New("deepseek fallback api key is required when fallback base url is set")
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
	if c.RateLimit.Enabled {
		if c.RateLimit.RPS <= 0 {
			return errors.New("rate_limit rps must be positive when rate limiting is enabled")
		}
		if c.RateLimit.Burst <= 0 {
			return errors.New("rate_limit burst must be positive when rate limiting is enabled")
		}
		if c.RateLimit.UserRPS < 0 {
			return errors.New("rate_limit user_rps must not be negative")
		}
		if c.RateLimit.UserBurst < 0 {
			return errors.New("rate_limit user_burst must not be negative")
		}
	}
	if err := c.validateAuth(); err != nil {
		return err
	}
	if err := c.validateQuota(); err != nil {
		return err
	}
	if err := c.validateEmbedding(); err != nil {
		return err
	}
	if err := c.validateMCP(); err != nil {
		return err
	}
	if c.CORS.MaxAge < 0 {
		return errors.New("cors max_age must not be negative")
	}
	wildcardOrigin := false
	for _, origin := range c.CORS.AllowedOrigins {
		origin = strings.TrimSpace(origin)
		if origin == "*" {
			wildcardOrigin = true
			continue
		}
		if err := validateCORSOrigin(origin); err != nil {
			return err
		}
	}
	if wildcardOrigin && c.CORS.AllowCredentials {
		return errors.New("cors allow_credentials cannot be combined with a wildcard origin")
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
	if c.Agent.DBReportMaxIterations <= 0 {
		return errors.New("agent db_report_max_iterations must be positive")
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
	if _, err := egress.New(c.Tools.HTTPAllowedHosts); err != nil {
		return fmt.Errorf("tools http_allowed_hosts: %w", err)
	}
	if c.History.MaxMessages < 0 {
		return errors.New("history max_messages must not be negative")
	}
	if err := c.validateTelemetryAndPricing(); err != nil {
		return err
	}
	if _, err := ParseLogLevel(c.Logging.Level); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(c.Logging.Format)) {
	case "text", "json":
	default:
		return fmt.Errorf("logging format %q must be text or json", c.Logging.Format)
	}
	// A disabled router ignores its numeric fields entirely: the feature is off,
	// so a stale value in the file must not block startup.
	if c.Router.Enabled {
		if c.Router.MaxParallel < 0 {
			return errors.New("router max_parallel must not be negative")
		}
		if c.Router.MaxAttempts < 0 {
			return errors.New("router max_attempts must not be negative")
		}
		if strings.TrimSpace(c.Router.NotifyURL) != "" {
			if _, err := url.Parse(c.Router.NotifyURL); err != nil {
				return fmt.Errorf("router notify_url: %w", err)
			}
		}
	}
	return nil
}

// validateTelemetryAndPricing rejects unusable observability configuration.
// Tracing and metrics are always on, so there is no enabled switch to check.
func (c *Config) validateTelemetryAndPricing() error {
	if err := c.validateTelemetry(); err != nil {
		return err
	}
	return c.validatePricing()
}

// validateEmbedding checks the optional embedding section. Without api_key the
// whole section is inert (RAG degrades to pure BM25), so nothing else is
// validated; with a key the section must actually be usable.
func (c *Config) validateEmbedding() error {
	c.Embedding.BaseURL = strings.TrimSpace(c.Embedding.BaseURL)
	c.Embedding.APIKey = strings.TrimSpace(c.Embedding.APIKey)
	c.Embedding.Model = strings.TrimSpace(c.Embedding.Model)
	if c.Embedding.APIKey == "" {
		return nil
	}
	if c.Embedding.Model == "" {
		return errors.New("embedding model is required when embedding api_key is set")
	}
	if c.Embedding.BaseURL == "" {
		return errors.New("embedding base url is required")
	}
	parsed, err := url.Parse(c.Embedding.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("embedding base_url %q must be a valid http(s) URL", c.Embedding.BaseURL)
	}
	if c.Embedding.BatchSize <= 0 {
		return errors.New("embedding batch_size must be positive when embedding api_key is set")
	}
	return nil
}

// validateMCP checks the optional mcp section. Enabled is *bool (see
// MCPServerConfig): absent defaults to true, an explicit `enabled: false`
// disables the server. Transport/name/command/url problems fail fast here so
// a bad declaration never reaches the connection layer.
func (c *Config) validateMCP() error {
	seen := make(map[string]bool, len(c.MCP.Servers))
	for i := range c.MCP.Servers {
		server := &c.MCP.Servers[i]
		server.Name = strings.TrimSpace(server.Name)
		server.Transport = strings.ToLower(strings.TrimSpace(server.Transport))
		server.URL = strings.TrimSpace(server.URL)
		if server.Name == "" {
			return errors.New("mcp server name is required")
		}
		if seen[server.Name] {
			return fmt.Errorf("mcp server name %q: duplicate", server.Name)
		}
		seen[server.Name] = true
		switch server.Transport {
		case "stdio":
			if server.Command == "" {
				return fmt.Errorf("mcp server %q: command is required for stdio transport", server.Name)
			}
		case "http":
			if server.URL == "" {
				return fmt.Errorf("mcp server %q: url is required for http transport", server.Name)
			}
			parsed, err := url.Parse(server.URL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return fmt.Errorf("mcp server %q: url %q must be a valid http(s) URL", server.Name, server.URL)
			}
		default:
			return fmt.Errorf("mcp server %q: transport must be stdio or http, got %q", server.Name, server.Transport)
		}
	}
	return nil
}

// validateAuth rejects an enabled auth section without a usable shared secret.
// While auth is disabled the secret is inert, so any value is accepted.
func (c *Config) validateAuth() error {
	if !c.Auth.Enabled {
		return nil
	}
	// Reject rather than trim: the same secret is used by an external signer,
	// so silently normalizing whitespace here would make every token fail with
	// no diagnostic.
	if c.Auth.JWTSecret != strings.TrimSpace(c.Auth.JWTSecret) {
		return errors.New("auth jwt_secret must not have leading or trailing whitespace")
	}
	if len(c.Auth.JWTSecret) < auth.MinSecretBytes {
		return fmt.Errorf("auth jwt_secret must be at least %d bytes when auth is enabled; set AUTH_JWT_SECRET", auth.MinSecretBytes)
	}
	return nil
}

// validateQuota rejects quota settings that could never take effect or would
// cap nothing. While the quota is disabled the limits are ignored, so any
// values are accepted.
func (c *Config) validateQuota() error {
	c.Quota.Period = strings.ToLower(strings.TrimSpace(c.Quota.Period))
	if !c.Quota.Enabled {
		return nil
	}
	if c.Quota.TokenLimit < 0 {
		return errors.New("quota token_limit must not be negative")
	}
	if c.Quota.CostLimitMicros < 0 {
		return errors.New("quota cost_limit_micros must not be negative")
	}
	if c.Quota.TokenLimit == 0 && c.Quota.CostLimitMicros == 0 {
		return errors.New("quota needs at least one of token_limit or cost_limit_micros when enabled")
	}
	switch c.Quota.Period {
	case "none", "daily":
	default:
		return fmt.Errorf("quota period %q must be none or daily", c.Quota.Period)
	}
	return nil
}

func (c *Config) validateTelemetry() error {
	if strings.TrimSpace(c.Telemetry.ServiceName) == "" {
		return errors.New("telemetry service_name is required")
	}
	if c.Telemetry.RetentionDays < 0 {
		return errors.New("telemetry retention_days must not be negative")
	}
	if endpoint := strings.TrimSpace(c.Telemetry.OTLPTraceEndpoint); endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil {
			return fmt.Errorf("telemetry otlp_trace_endpoint %q: %w", endpoint, err)
		}
		if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("telemetry otlp_trace_endpoint %q must be a valid http(s) URL", endpoint)
		}
	}
	return nil
}

// validatePricing delegates to the telemetry price table so the YAML shape and
// the runtime table cannot drift apart.
func (c *Config) validatePricing() error {
	entries := make([]telemetry.PriceEntry, 0, len(c.Pricing.Models))
	for _, model := range c.Pricing.Models {
		entries = append(entries, telemetry.PriceEntry{
			Name:           model.Name,
			InputCacheHit:  model.InputCacheHit,
			InputCacheMiss: model.InputCacheMiss,
			Output:         model.Output,
		})
	}
	if _, err := telemetry.NewPriceTable(c.Pricing.Currency, c.Pricing.Version, entries); err != nil {
		return fmt.Errorf("pricing: %w", err)
	}
	return nil
}

// validateCORSOrigin accepts an exact http(s) origin, the literal "null" for
// sandboxed documents, or an empty string (ignored). Wildcards and credentials
// are handled by the caller.
func validateCORSOrigin(origin string) error {
	if origin == "" || origin == "null" {
		return nil
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return fmt.Errorf("cors origin %q: %w", origin, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("cors origin %q must use http or https", origin)
	}
	if parsed.Host == "" {
		return fmt.Errorf("cors origin %q must include a host", origin)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("cors origin %q must not include a path, query, fragment, or credentials", origin)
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
