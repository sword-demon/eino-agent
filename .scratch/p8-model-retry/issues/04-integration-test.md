# 04: 集成测试（假供应商）

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** 用 `httptest` 假 OpenAI 供应商做端到端重试/故障转移验证。

**Blocked by:** 03

**Status:** resolved

- [x] 新增 `internal/agent/retry_integration_test.go`（`package agent_test`）：`httptest.Server` 实现最小 `/chat/completions`，按请求计数返回脚本化响应。
- [x] 用例 1：首次 500、第二次 200 → `agent.Generate` 成功，请求计数 = 2。
- [x] 用例 2：首次 400 → 不重试，请求计数 = 1，返回错误。
- [x] 用例 3：主模型始终 500 + 备用模型 200 → 主模型请求耗尽重试后切备用，最终成功；断言两个 server 都被命中。
- [x] 用例 4：`context.Canceled` 不重试，请求计数 = 1。
- [x] `go test ./internal/agent/...` 通过；`./scripts/coverage.sh` 不跌破门槛。

## Answer

**实现**（`internal/agent/retry_integration_test.go`，`package agent_test`）：

- `fakeProvider`：`httptest.Server` 上的最小 OpenAI 兼容端点，按请求序号取脚本化状态码，200 返回固定 assistant 消息 + usage；`requests` 用 `atomic.Int32` 计数。
- `TestRetryIntegrationTransientThenSuccess`：500 → 200，请求数 2。
- `TestRetryIntegrationClientErrorNotRetried`：400，请求数 1 且返回错误。
- `TestFailoverIntegrationSwitchesProvider`：主 provider 恒 500，重试 2 次耗尽（3 次请求）后切备用 provider（1 次请求），最终成功。
- `TestRetryIntegrationCanceledNotRetried`：handler 在响应前取消调用方 ctx，返回 500；请求数 1，不重试。

**结果**：`go test ./internal/agent/` 49 passed；`./scripts/coverage.sh` 全绿（agent 90.5%）。

**与票面措辞的差异**：票面写「`agent.Generate` 成功」，但 `agent.Agent` 只暴露 `Chat` / `ChatWithHistory`（`internal/agent/agent.go:213`），没有 `Generate`。测试走 `a.Chat`，重试/故障转移层在同一模型调用路径上，断言等价。

**踩坑**：最初把 handler 写成阻塞到 `<-r.Context().Done()`，而 `httptest.Server.Close()` 会等所有 handler 返回 → 测试 90s 超时死锁。改为 handler 主动 `cancel()` 后立即返回。

## Comments
