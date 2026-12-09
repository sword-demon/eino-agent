# 01: 配置字段与环境变量

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `internal/config` 新增重试与故障转移配置。

**Blocked by:** 无

**Status:** resolved

- [x] `DeepSeekConfig` 新增 `MaxRetries int`（`mapstructure:"max_retries"`）、`FallbackModel string`、`FallbackBaseURL string`、`FallbackAPIKey string`。
- [x] 默认值：`deepseek.max_retries = 2`；其余三项默认空字符串。
- [x] env 覆盖：`DEEPSEEK_MAX_RETRIES`（`envInt`）、`DEEPSEEK_FALLBACK_MODEL`、`DEEPSEEK_FALLBACK_BASE_URL`、`DEEPSEEK_FALLBACK_API_KEY`（`os.LookupEnv`）。
- [x] `Validate()`：`max_retries < 0` 报错；`fallback_model` 非空但 `fallback_base_url` 非空且 `fallback_api_key` 为空时报错（避免半套凭据）。
- [x] `config.yaml` 与 `.env.example` 补注释示例（默认不配 fallback）。
- [x] 单元测试：默认值、env 覆盖、负数校验、半套凭据校验。
- [x] `go test ./internal/config/...`、`go vet` 通过。

## Answer

**实现**（`internal/config/config.go`）：

- `DeepSeekConfig` 增 4 个字段：`MaxRetries`（`max_retries`）、`FallbackModel`、`FallbackBaseURL`、`FallbackAPIKey`。
- 默认值 `max_retries: 2`，三个 fallback 默认空 → 默认行为是「有重试、无故障转移」。
- env 覆盖：`DEEPSEEK_MAX_RETRIES` 走 `envInt`；三个 fallback 走 `os.LookupEnv`（与 `DEEPSEEK_MODEL` 同体例）。
- `Validate()`：`max_retries < 0` 报错；`fallback_base_url` 非空但 `fallback_api_key` 为空报错——防止把主 Key 发给另一家供应商。`fallback_model` 空时其余 fallback 字段不校验（关闭状态不引入约束）。
- `config.yaml` 在 `deepseek:` 段补三行注释示例；`.env.example` 补四个 env 注释。
- 测试：默认值、YAML+env 双层覆盖、负数、半套凭据共 4 组；新增 `loadConfigWithDeepSeek` 辅助函数（`loadConfig` 已自带 `deepseek:` 块，不能重复声明）。

**结果**：`go test ./internal/config/` 87 passed，`go vet`/`gofmt` 干净。


## Comments

**评审修复（Standards + Spec 双轴同源）**：`Validate()` 原先漏掉 `FallbackModel != ""` 条件，导致「设了 `fallback_base_url` 但没设 `fallback_model`」这种故障转移关闭状态的配置也会启动失败，违背 D3。已补上该条件并新增 `TestLoadAllowsInertFallbackFieldsWhenFailoverDisabled` 守护禁用态。同时把 `loadConfigWithDeepSeek` 与 `loadConfig` 合并成一个带两个参数的辅助函数，消除重复。
