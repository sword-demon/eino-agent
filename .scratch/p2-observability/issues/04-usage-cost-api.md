# 04: 用量与成本对外接口

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 把已采集的用量/成本暴露给客户端：SSE `done` 与 `interrupt`、非流式响应带上 `usage` 与 `cost`；消息列表的 assistant 消息带每条用量；新增 `/api/sessions/:id/usage`、`/api/cost/summary`、`/api/traces`、`/api/traces/:trace_id`。

**Blocked by:** 01, 02

**Status:** ready-for-agent

- [ ] `done`、`interrupt`、非流式响应新增 `usage{prompt_tokens,cached_tokens,completion_tokens,total_tokens}` 与 `cost{amount_micros,currency,unpriced}`；`interrupt` 是「到目前为止」的部分用量。
- [ ] 消息列表的 assistant 项带 `usage` 与 `cost`（按 `message_id` 关联 `model_calls`）；user 消息不带或为空。
- [ ] `GET /api/sessions/:id/usage`：会话 totals、按回合、按 Agent 聚合；会话不存在返回业务码 400。
- [ ] `GET /api/cost/summary?from=&to=&group_by=model|agent|session`：时间段过滤、分组聚合与 totals；`group_by` 非法或时间格式非法返回 400。
- [ ] `GET /api/traces?session_id=&limit=`：按时间倒序的 trace 列表（含 trace_id、turn_id、起止、耗时、状态、成本）；`limit` 有上限。
- [ ] `GET /api/traces/:trace_id`：span 树 JSON（span_id、parent_span_id、name、kind、时间、耗时、状态、元数据）；不存在返回业务码 400。
- [ ] `/metrics` 不套信封（与 03 对齐）；所有其他新接口沿用 `{code,message,data,trace_id}`。
- [ ] 集成测试覆盖上述字段与聚合结果，包含未定价（`unpriced=true`）与恢复后同 turn 汇总。
- [ ] `go test ./...`、`go test -race ./...`、`go vet ./...` 通过；覆盖率门槛不降。

## Answer
