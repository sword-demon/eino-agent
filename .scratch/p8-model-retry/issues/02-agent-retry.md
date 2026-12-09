# 02: 重试/故障转移策略与 Options 透传

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `internal/agent` 构造 ADK 原生重试/故障转移配置并透传到主 Agent 与全部子 Agent。

**Blocked by:** 无

**Status:** resolved

- [x] 新增 `internal/agent/retry.go`：
  - `isRetryable(ctx, err) bool`：`ctx.Err() != nil` 或 `context.Canceled` → false；`*openai.APIError` 的 `HTTPStatusCode == 429 || >= 500` → true，其余 4xx → false；非 APIError → true（网络/IO）。
  - `ModelRetryConfig(maxRetries int) *adk.ModelRetryConfig`：`MaxRetries <= 0` 返回 nil；`ShouldRetry` 委托 `isRetryable`，返回 `&adk.TypedRetryDecision[*schema.Message]{Retry: ...}`。
  - `ModelFailoverConfig(fallback model.BaseModel[*schema.Message]) *adk.ModelFailoverConfig[*schema.Message]`：`fallback == nil` 返回 nil；`MaxRetries: 1`；`ShouldFailover` 剥离 `*adk.RetryExhaustedError` 后用 `isRetryable` 判定；`GetFailoverModel` 返回备用模型 + nil 输入。
- [x] `Options` 新增 `ModelRetry *adk.ModelRetryConfig` 与 `ModelFailover *adk.ModelFailoverConfig[*schema.Message]`，同时写入主 Agent 与每个子 Agent 的 `adk.ChatModelAgentConfig`。
- [x] 单元测试（`internal/agent/retry_test.go`）：`isRetryable` 表驱动（429/500/503/400/401/403/context.Canceled/ctx 已取消/普通 error）；构造器 nil 语义；`ShouldFailover` 能解包 `RetryExhaustedError`。
- [x] 单元测试（`internal/agent/agent_test.go` 补）：带重试配置的 Agent 在 stub 模型首次报 500、第二次成功时返回成功结果；400 时不重试。
- [x] `go test ./internal/agent/...`、`go vet` 通过。

## Answer

**实现**：

- 新增 `internal/agent/retry.go`（约 70 行）：
  - `isRetryable(ctx, err)`：`ctx.Err() != nil` → false；`context.Canceled`/`DeadlineExceeded` → false；`*openai.APIError` 的 `HTTPStatusCode` 为 429 或 ≥500 → true，其余状态码（含无状态码的 APIError）→ false；非 APIError（网络/IO）→ true。
  - `ModelRetryConfig(maxRetries)`：`<= 0` 返回 nil（不包重试层）；否则 `MaxRetries` + `ShouldRetry` 委托 `isRetryable`。`BackoffFunc` 留空，用 ADK 默认指数退避 + 抖动。
  - `ModelFailoverConfig(fallback)`：`nil` 返回 nil；`MaxRetries: 1`；`ShouldFailover` 先 `errors.As` 解包 `*adk.RetryExhaustedError` 再分类；`GetFailoverModel` 恒返回备用模型与 nil 输入。
- `Options` 增 `ModelRetry` / `ModelFailover`，同时写入主 Agent 与每个子 Agent 的 `adk.ChatModelAgentConfig`（四条链路一致）。
- 测试：`isRetryable` 13 个表驱动用例；两个构造器的 nil 语义与回调行为；`ShouldFailover` 解包耗尽错误；`flakyModel` 驱动真实 Agent —— 500 后重试成功（2 次调用）、400 不重试（1 次调用）。
- `retry.go` 语句覆盖率 100%。

**结果**：`go test ./internal/agent/` 40 passed，`go vet`/`gofmt` 干净。


## Comments

**评审修复（双轴同源，2 个真实缺陷）**：

1. **流式中途 4xx 会被误判为可重试**。eino-ext 的 `*openai.APIError` 只在 `Generate`/`Stream` 创建期转换；流已开始后的错误由 acl 层 `fmt.Errorf("failed to receive stream chunk: %w", ...)` 包装，内层是 go-openai 的 `*openai.APIError`，类型不同、`errors.As` 匹配不上，落到「非 APIError → 可重试」分支。修复：同时检查 `goai.APIError`，并新增 `goai.RequestError`（非 JSON 错误体，如代理返回 HTML 400）——两者都按 `HTTPStatusCode` 分类。
2. **`http.Client.Timeout` 被当成「永不重试」**。Go 的 `http.timeoutError.Is` 匹配 `context.DeadlineExceeded`，而生产配置了 `Timeout: cfg.DeepSeek.Timeout`，导致最常见的瞬断反而不重试。修复：去掉对 `DeadlineExceeded` 的显式排除——`ctx.Err() != nil` 已能区分「调用方取消」与「客户端自身超时」。

**新增测试**：流式中途 400/503、非 JSON 400/502、`url.Error`+超时错误；agent 级 400/401/403 不重试（表驱动）；**重试耗尽 → 切备用模型**的端到端用例（主模型 3 次全 502，备用模型成功）。`failoverAttempts = 1` 提为具名常量。
