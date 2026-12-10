# 04: 遥测与成本报表的用户隔离

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 让成本报表、追踪列表与追踪详情只对资源归属者可见。

**Blocked by:** 02

**Status:** resolved

- [x] `GET /api/cost/summary`：`AggregateQuery` 带 `UserID: requestUserID(c)`。
- [x] `GET /api/traces?session_id=`：查询前用 `GetSession(requestUserID(c), sessionID)` 校验归属；未知或他人会话走 `sessionFailure`（与现有会话端点一致）。
- [x] `GET /api/traces/:trace_id`：取到 spans 后校验 `spans[0].SessionID` 的归属；不属于当前用户时返回 `CodeBadRequest + "trace not found"`（不泄露存在性）。`h.sessions` 为 nil 时保持现状（测试/降级部署），生产装配永远非 nil。
- [x] 会话用量 `/api/sessions/:id/usage` 与消息列表已通过 `GetSession` 隔离，核对无遗漏。
- [x] 集成测试：
  - 用户 A、B 各有模型调用记录，`/api/cost/summary` 各只看到自己的 `model_calls`；
  - B 用自己的令牌查 A 的 `session_id` 追踪列表 → 403；
  - B 用自己的令牌查 A 的 trace 详情 → `trace not found`；
  - auth 关闭时（demo-user）现有遥测测试不回归。

## Answer

`costSummary` 直接把 `requestUserID(c)` 放进 `AggregateQuery.UserID`。`listTraces` 在查 span 之前先 `GetSession`，把「会话不存在」与「不是你的」都交给既有 `sessionFailure`（前者 400、后者 403）。`traceDetail` 没有 session 参数，只能先取 spans，再用 `spans[0].SessionID` 反查归属；对他人的 trace 返回与不存在完全相同的 `trace not found`，避免用 trace ID 探测存在性。内部错误（DB 故障）仍走 500 日志，不伪装成 not found。

`spans` 不新增 `user_id`：归属以 `sessions` 为单一事实来源，避免两处归属漂移。

测试新增 `telemetry_isolation_integration_test.go`：A/B 各造调用后成本报表各看各的；B 查 A 的追踪列表与会话用量得到 403；B 查 A 的 trace 详情得到 `trace not found`，A 自己可读。`go test ./...` 736 passed；`go vet` 干净。

## Comments
