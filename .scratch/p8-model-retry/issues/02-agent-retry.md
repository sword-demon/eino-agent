# 02: 重试/故障转移策略与 Options 透传

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `internal/agent` 构造 ADK 原生重试/故障转移配置并透传到主 Agent 与全部子 Agent。

**Blocked by:** 无

**Status:** ready-for-agent

- [ ] 新增 `internal/agent/retry.go`：
  - `isRetryable(ctx, err) bool`：`ctx.Err() != nil` 或 `context.Canceled` → false；`*openai.APIError` 的 `HTTPStatusCode == 429 || >= 500` → true，其余 4xx → false；非 APIError → true（网络/IO）。
  - `ModelRetryConfig(maxRetries int) *adk.ModelRetryConfig`：`MaxRetries <= 0` 返回 nil；`ShouldRetry` 委托 `isRetryable`，返回 `&adk.TypedRetryDecision[*schema.Message]{Retry: ...}`。
  - `ModelFailoverConfig(fallback model.BaseModel[*schema.Message]) *adk.ModelFailoverConfig[*schema.Message]`：`fallback == nil` 返回 nil；`MaxRetries: 1`；`ShouldFailover` 剥离 `*adk.RetryExhaustedError` 后用 `isRetryable` 判定；`GetFailoverModel` 返回备用模型 + nil 输入。
- [ ] `Options` 新增 `ModelRetry *adk.ModelRetryConfig` 与 `ModelFailover *adk.ModelFailoverConfig[*schema.Message]`，同时写入主 Agent 与每个子 Agent 的 `adk.ChatModelAgentConfig`。
- [ ] 单元测试（`internal/agent/retry_test.go`）：`isRetryable` 表驱动（429/500/503/400/401/403/context.Canceled/ctx 已取消/普通 error）；构造器 nil 语义；`ShouldFailover` 能解包 `RetryExhaustedError`。
- [ ] 单元测试（`internal/agent/agent_test.go` 补）：带重试配置的 Agent 在 stub 模型首次报 500、第二次成功时返回成功结果；400 时不重试。
- [ ] `go test ./internal/agent/...`、`go vet` 通过。

## Answer

## Comments
