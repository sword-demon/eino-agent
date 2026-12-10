# 03: 每用户配额

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 让配额与 `/api/quota` 只统计当前用户，并为历史数据回填归属。

**Blocked by:** 02

**Status:** open

- [ ] `store.ModelCall` 增 `UserID string`（`type:text;not null;default:''`，索引 `idx_model_calls_user_started` 与 `started_at` 复合）。
- [ ] `store.Open` 在 `AutoMigrate` 后执行幂等回填：`UPDATE model_calls SET user_id = COALESCE((SELECT user_id FROM sessions WHERE sessions.id = model_calls.session_id), '') WHERE user_id = ''`，失败即返回错误。
- [ ] `store.SumQuery` / `store.AggregateQuery` 增 `UserID string`；非空时加 `user_id = ?` 过滤。`SumModelCallUsage` 与 `AggregateModelCalls` 测试覆盖按用户过滤与空值不过滤。
- [ ] `telemetry.TurnAttrs` 增 `UserID`；`Recorder.StartTurn` 保存到 `Turn`；`finishModelCall` 写入 `ModelCall.UserID`；`conversation.startTurn` 传 `session.UserID`。
- [ ] `conversation.QuotaGate`：`UsageFunc` 改为 `func(ctx, userID string, from, to time.Time)`；`Check(ctx, userID)`、`Status(ctx, userID)`；`QuotaScope` 改为 `"user"`；`Service.QuotaStatus(ctx, userID)`，`Chat`/`Resume` 用 `defaultUserID(input.UserID)` 检查。
- [ ] `cmd/server/main.go`：`Usage` 闭包把 `userID` 传给 `SumModelCallUsage`。
- [ ] 测试：gate 单测改为按用户；新增「A 用量 100、限额 50 → A 拒绝、B 通过」；store 回填单测（旧行 user_id 为空启动后被填上）。
- [ ] `go test ./...` 通过；现有 quota e2e 场景（auth 关闭、demo-user）语义不变。

## Answer

## Comments
