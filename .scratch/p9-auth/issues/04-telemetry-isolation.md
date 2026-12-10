# 04: 遥测与成本报表的用户隔离

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 让成本报表、追踪列表与追踪详情只对资源归属者可见。

**Blocked by:** 02

**Status:** open

- [ ] `GET /api/cost/summary`：`AggregateQuery` 带 `UserID: requestUserID(c)`。
- [ ] `GET /api/traces?session_id=`：查询前用 `GetSession(requestUserID(c), sessionID)` 校验归属；未知或他人会话走 `sessionFailure`（与现有会话端点一致）。
- [ ] `GET /api/traces/:trace_id`：取到 spans 后校验 `spans[0].SessionID` 的归属；不属于当前用户时返回 `CodeBadRequest + "trace not found"`（不泄露存在性）。`h.sessions` 为 nil 时保持现状（测试/降级部署），生产装配永远非 nil。
- [ ] 会话用量 `/api/sessions/:id/usage` 与消息列表已通过 `GetSession` 隔离，核对无遗漏即可。
- [ ] 集成测试：
  - 用户 A、B 各有模型调用记录，`/api/cost/summary` 各只看到自己的 `model_calls`；
  - B 用自己的令牌查 A 的 `session_id` 追踪列表 → 403；
  - B 用自己的令牌查 A 的 trace 详情 → `trace not found`；
  - auth 关闭时（demo-user）现有遥测测试不回归。

## Answer

## Comments
