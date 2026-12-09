# 03: main.go 装配与日志

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `cmd/server/main.go` 按配置构造重试与备用模型并装配到 Agent。

**Blocked by:** 01, 02

**Status:** resolved

- [x] 主模型构造不变；`cfg.DeepSeek.MaxRetries > 0` 时构造 `agent.ModelRetryConfig(...)` 并 `logger.Info("model retry enabled", "max_retries", n)`。
- [x] `cfg.DeepSeek.FallbackModel` 非空时，用 `fallback_base_url`/`fallback_api_key`（空则回退主配置）构造第二个 `openai.NewChatModel`，再 `agent.ModelFailoverConfig(...)` 并 `logger.Info("model failover enabled", "fallback_model", name)`；构造失败返回明确错误。
- [x] 两者写入 `agent.Options{ModelRetry: ..., ModelFailover: ...}`。
- [x] 关闭时保持现有行为（Options 零值 → 无重试层）。
- [x] `go build ./...`、`go vet ./...` 通过。

## Answer

**实现**（`cmd/server/main.go`）：

- 新增 `modelReliabilityOptions(cfg.DeepSeekConfig, logger)`：从配置产出 `agent.Options` 的重试/故障转移字段。
  - `MaxRetries > 0` → `agent.ModelRetryConfig`，日志 `model retry enabled` + 次数。
  - `FallbackModel` trim 后为空 → 直接返回（故障转移关闭，零值 Options 保持 P1 行为）。
  - `FallbackModel` 非空 → `fallback_base_url`/`fallback_api_key` trim 后为空则回退主配置，用同一 `openai.NewChatModel` 构造备用模型，`agent.ModelFailoverConfig`，日志 `model failover enabled` + 模型名；构造失败返回 `build fallback chat model: %w`。
- `agent.Options{... ModelRetry, ModelFailover}` 装配到 `NewWithSubAgentsAndOptions`，主 Agent 与三个子 Agent 共享。
- 测试 `cmd/server/model_reliability_test.go`：表驱动覆盖默认全关、仅重试、复用主凭据、覆盖 base_url/api_key 四种组合，断言 nil 语义与 `MaxRetries` 透传；另一条测试用日志断言 `fallback_model` 已 trim。
- 备用模型的 API Key 只在构造时读取配置，不打印、不写日志。

**结果**：`go build ./...`、`go vet ./...`、`go test ./cmd/server/`（15 passed）、`go test ./internal/agent/ ./internal/config/`（133 passed）全通过。


## Comments

**评审修复（Standards + Spec 双轴）**：

1. 硬违规（security.md：不得硬编码密钥）：测试里三处 API key 字面量 → 换成 `test-key` 假值，并合并为表驱动。
2. 未使用的 `ctx` 参数：`modelReliabilityOptions` 去掉 `ctx`，调用点同步。
3. TrimSpace 只用于判空却转发原值 → trim 一次后转发 trim 值，并加日志断言测试。
4. 错误分支返回 `agent.Options{}` 丢掉已构造的重试配置 → 改为返回 `options`。
5. `quietLogger` 与 `mcpTestLogger` 重复 → 删除 `quietLogger`，复用同包 `mcpTestLogger`。
6. 未覆盖 override 分支 → 新增 `failover overrides base url and key` 用例。

**未修复并说明**：错误分支（`openai.NewChatModel` 失败）在本依赖版本里不可达 —— `eino-ext/components/model/openai@v0.1.13` 的 `NewChatModel` 只在 `config == nil` 时返回错误，其余路径一律成功。分支保留作为防御（依赖升级后可能变），不写无法触发的测试。
