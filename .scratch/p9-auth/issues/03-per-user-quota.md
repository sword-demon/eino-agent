# 03: 每用户配额

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 让配额与 `/api/quota` 只统计当前用户，并为历史数据回填归属。

**Blocked by:** 02

**Status:** resolved

- [x] `store.ModelCall` 增 `UserID string`（`type:text;not null;default:''`，索引 `idx_model_calls_user_started` 与 `started_at` 复合）。
- [x] `store.Open` 在 `AutoMigrate` 后执行幂等回填：`UPDATE model_calls SET user_id = COALESCE((SELECT user_id FROM sessions WHERE sessions.id = model_calls.session_id), '') WHERE user_id = ''`，失败即返回错误。
- [x] `store.SumQuery` / `store.AggregateQuery` 增 `UserID string`；非空时加 `user_id = ?` 过滤。`SumModelCallUsage` 与 `AggregateModelCalls` 测试覆盖按用户过滤与空值不过滤。
- [x] `telemetry.TurnAttrs` 增 `UserID`；`Recorder.StartTurn` 保存到 `Turn`；`finishModelCall` 写入 `ModelCall.UserID`；`conversation.startTurn` 传 `session.UserID`。
- [x] `conversation.QuotaGate`：`UsageFunc` 改为 `func(ctx, userID string, from, to time.Time)`；`Check(ctx, userID)`、`Status(ctx, userID)`；`QuotaScope` 改为 `"user"`；`Service.QuotaStatus(ctx, userID)`；`Chat`/`ChatStream` 用 `defaultUserID(input.UserID)` 检查（`Resume` 延续既有行为，不做配额检查）。
- [x] `cmd/server/main.go`：`Usage` 闭包把 `userID` 传给 `SumModelCallUsage`。
- [x] 测试：gate 单测改为按用户；新增「A 超限 → A 拒绝、B 通过、B 的 Status 只看到自己」；store 覆盖按用户过滤 + 空值全量 + 回填；recorder 断言 `ModelCall.UserID`。
- [x] `go test ./...` 通过。

## Answer

写入链路：`conversation.startTurn` 把 `session.UserID` 放进 `TurnAttrs`，`Recorder.StartTurn` 存到 `Turn.userID`，`finishModelCall` 写进每条 `ModelCall`。历史行在 `store.Open` 的 `AutoMigrate` 之后按 `session_id` 回填，幂等且失败即启动失败。

读取链路：`SumQuery.UserID` / `AggregateQuery.UserID` 非空才过滤；配额 gate 的 `UsageFunc` 与 `Check`/`Status` 都显式接收 userID，`QuotaScope` 改为 `"user"`。HTTP 层 `/api/quota` 传 `requestUserID(c)`，auth 关闭时即 `demo-user`。

测试被迫暴露的既有假设：quota 种子数据原来不写 `UserID`，改成按用户过滤后会被漏掉——已在 `seedQuotaUsage` / `quotaCall` 里补 `demo-user`，指标与日志断言从 `scope="global"` 改为 `scope="user"`。`go test ./...` 734 passed；`go vet` 干净。

## Comments
