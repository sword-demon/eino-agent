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

- 新增 `modelReliabilityOptions(ctx, cfg.DeepSeekConfig, logger)`：从配置产出 `agent.Options` 的重试/故障转移字段。
  - `MaxRetries > 0` → `agent.ModelRetryConfig`，日志 `model retry enabled` + 次数。
  - `FallbackModel` 空 → 直接返回（故障转移关闭，零值 Options 保持 P1 行为）。
  - `FallbackModel` 非空 → `fallback_base_url`/`fallback_api_key` 空则回退主配置，用同一 `openai.NewChatModel` 构造备用模型，`agent.ModelFailoverConfig`，日志 `model failover enabled` + 模型名；构造失败返回 `build fallback chat model: %w`。
- `agent.Options{... ModelRetry, ModelFailover}` 装配到 `NewWithSubAgentsAndOptions`，主 Agent 与三个子 Agent 共享。
- 测试 `cmd/server/model_reliability_test.go`：默认全关、仅重试、重试+故障转移三种组合，断言 nil 语义与 `MaxRetries` 透传。
- 备用模型的 API Key 只在构造时读取配置，不打印、不写日志。

**结果**：`go build ./...`、`go vet ./...`、`go test ./cmd/server/`（12 passed）全通过。


## Comments
