# 04: 集成测试（假供应商）

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** 用 `httptest` 假 OpenAI 供应商做端到端重试/故障转移验证。

**Blocked by:** 03

**Status:** ready-for-agent

- [ ] 新增 `internal/agent/retry_integration_test.go`（`package agent_test`）：`httptest.Server` 实现最小 `/chat/completions`，按请求计数返回脚本化响应。
- [ ] 用例 1：首次 500、第二次 200 → `agent.Generate` 成功，请求计数 = 2。
- [ ] 用例 2：首次 400 → 不重试，请求计数 = 1，返回错误。
- [ ] 用例 3：主模型始终 500 + 备用模型 200 → 主模型请求耗尽重试后切备用，最终成功；断言两个 server 都被命中。
- [ ] 用例 4：`context.Canceled` 不重试，请求计数 = 1。
- [ ] `go test ./internal/agent/...` 通过；`./scripts/coverage.sh` 不跌破门槛。

## Answer

## Comments
