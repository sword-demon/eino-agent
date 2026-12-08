# 04: 用量与成本对外接口

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 把已采集的用量/成本暴露给客户端：SSE `done` 与 `interrupt`、非流式响应带上 `usage` 与 `cost`；消息列表的 assistant 消息带每条用量；新增 `/api/sessions/:id/usage`、`/api/cost/summary`、`/api/traces`、`/api/traces/:trace_id`。

**Blocked by:** 01, 02

**Status:** resolved

- [x] `done`、`interrupt`、非流式响应新增 `usage{prompt_tokens,cached_tokens,completion_tokens,total_tokens}` 与 `cost{amount_micros,currency,unpriced}`；`interrupt` 是「到目前为止」的部分用量。
- [x] 消息列表的 assistant 项带 `usage` 与 `cost`（按 `message_id` 关联 `model_calls`）；user 消息不带或为空。
- [x] `GET /api/sessions/:id/usage`：会话 totals、按回合、按 Agent 聚合；会话不存在返回业务码 400。
- [x] `GET /api/cost/summary?from=&to=&group_by=model|agent|session`：时间段过滤、分组聚合与 totals；`group_by` 非法或时间格式非法返回 400。
- [x] `GET /api/traces?session_id=&limit=`：按时间倒序的 trace 列表（含 trace_id、turn_id、起止、耗时、状态、成本）；`limit` 有上限。
- [x] `GET /api/traces/:trace_id`：span 树 JSON（span_id、parent_span_id、name、kind、时间、耗时、状态、元数据）；不存在返回业务码 400。
- [x] `/metrics` 不套信封（与 03 对齐）；所有其他新接口沿用 `{code,message,data,trace_id}`。
- [x] 集成测试覆盖上述字段与聚合结果，包含未定价（`unpriced=true`）与恢复后同 turn 汇总。
- [x] `go test ./...`、`go test -race ./...`、`go vet ./...` 通过；覆盖率门槛不降。

## Answer

实现并验证完成：

- `internal/httpx/telemetry.go` 新增四个查询端点：`/api/sessions/:id/usage`（totals + 按回合 + 按 Agent）、`/api/cost/summary`（`group_by` 白名单 model/agent/session、RFC3339 时间过滤）、`/api/traces`（按时间倒序、`limit` 上限 100）、`/api/traces/:trace_id`（span 树，父节点缺失时提为 root）。会话不存在、trace 不存在、参数非法均返回业务码 400。
- `usage`/`cost` 覆盖 SSE `done`、`interrupt`（部分用量）与非流式响应；`Resume` 的 done 也带本段用量。未定价模型输出 `amount_micros=0`、`unpriced=true`，货币仍为 `CNY`（`telemetry.DefaultCurrency`）。
- 消息列表按 `message_id` 批量关联 `model_calls`（一次查询，避免 N+1），只有 assistant 项带 `usage`/`cost`；查询失败只记 Warn，列表照常返回。
- 聚合一律读时 `SUM`/`GROUP BY`，不建聚合表；`store` 不依赖 `telemetry`，`conversation` 不依赖 `dto`（`TurnUsage` 在 httpx 层转成 `dto.Usage`/`dto.Cost`）。
- 集成测试 `internal/httpx/telemetry_api_integration_test.go` 9 个用例覆盖：done/非流式/interrupt 的字段、消息列表归属、会话聚合、三种 `group_by` 与 4 条非法参数、trace 列表与 span 树父子链、未定价、恢复后同 turn 汇总（1 条回合、2 次调用、2 条 trace）。
- `scripts/e2e.sh` 增加断言：真实回合的 `done` 含 usage/cost、`/api/traces` 能查到该会话的 trace、`/metrics` 暴露 `agent_turns_total`。
- 验证：`go test ./...` 487 通过、`go test -race ./...` 通过、`go vet ./...` 干净；覆盖率 httpx 82.8%、telemetry 85.9%，门槛未降。
