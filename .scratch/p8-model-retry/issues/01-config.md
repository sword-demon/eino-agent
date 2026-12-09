# 01: 配置字段与环境变量

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `internal/config` 新增重试与故障转移配置。

**Blocked by:** 无

**Status:** ready-for-agent

- [ ] `DeepSeekConfig` 新增 `MaxRetries int`（`mapstructure:"max_retries"`）、`FallbackModel string`、`FallbackBaseURL string`、`FallbackAPIKey string`。
- [ ] 默认值：`deepseek.max_retries = 2`；其余三项默认空字符串。
- [ ] env 覆盖：`DEEPSEEK_MAX_RETRIES`（`envInt`）、`DEEPSEEK_FALLBACK_MODEL`、`DEEPSEEK_FALLBACK_BASE_URL`、`DEEPSEEK_FALLBACK_API_KEY`（`os.LookupEnv`）。
- [ ] `Validate()`：`max_retries < 0` 报错；`fallback_model` 非空但 `fallback_base_url` 非空且 `fallback_api_key` 为空时报错（避免半套凭据）。
- [ ] `config.yaml` 与 `.env.example` 补注释示例（默认不配 fallback）。
- [ ] 单元测试：默认值、env 覆盖、负数校验、半套凭据校验。
- [ ] `go test ./internal/config/...`、`go vet` 通过。

## Answer

## Comments
