# 02: 回合启动配额检查点

**Spec:** [P3 配额](../spec.md)

**What to build:** `beginTurn` 后、模型调用前的配额检查；超限返回 `ErrQuotaExceeded`；幂等重放放行。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/conversation` 新增 quota 检查（独立小类型，如 `quotaChecker`，注入 store 聚合结果）：位置在 `beginTurn` 拿锁并处理幂等重放之后、`prepareTurn`/模型调用之前；`Stream` 与 `Chat` 两条路径都生效。
- [x] 检查逻辑：token 与金额两个维度任一超限即拒；`period=daily` 时窗口为本地自然日 `[day_start, day_end)`，`none` 为无界窗口（全部历史）；每日窗口的 `reset_at` = 次日 0 点。
- [x] `ErrQuotaExceeded`（或等价类型）携带 `{scope, period, limit, observed, reset_at?}`，供 HTTP 层组装信封。
- [x] 幂等重放命中 → 在检查之前放行（spec D7：重放不新增成本，不拒、不重复计数）。
- [x] 进行中回合不受影响：检查只在回合启动时执行一次（spec D5）。
- [x] 单元/集成测试：超限拒绝（token 维度、金额维度、daily 窗口边界）；未超限放行；幂等重放绕过检查；检查失败（如 store 错误）时的行为定义并测试——**fail open**（记日志放行，配额是保护机制，故障时不许把服务锁死，对应 spec「遥测故障不影响对话」精神）。
- [x] `go test ./...`、`go vet` 通过。

## Answer

实现并验证完成：

- 新文件 `internal/conversation/quota.go`：`QuotaGate`（`tokenLimit`/`costLimitMicros`/`period`/`now`/`usage`/`logger`）+ `QuotaExceededError`（实现 `Unwrap` 到哨兵 `ErrQuotaExceeded`，携带 `Period`、`Token *Dimension`、`Cost *Dimension`、`ResetAt *time.Time`，`Dimension{Limit, Observed}` 带完整 JSON 标签供 ticket 03 直接组信封）+ `UsageFunc` 接缝（`func(ctx, from, to) (store.UsageTotals, error)`，gate 不依赖 store 具体类型）。`Check`：nil gate / 双零 limit / nil usage → 放行；usage 出错 → **fail open**（`logger.Warn("quota check failed; failing open")` 后返回 nil，gate 自带 logger 注入，调用方零负担）；超限 → 两维度都算好一次性报告。
- 窗口计算 `window(now)`：`daily` → 本地时区自然日 `[dayStart, dayStart+24h)`，`ResetAt = dayEnd`；`none` → 零值 From/To（无界，复用 ticket 01 `SumModelCallUsage` 的语义），`ResetAt = nil`。与 ticket 01 的 `[from, to)` 右开语义严丝合缝。
- `service.go`：`Service` 加 `quota *QuotaGate` 字段（nil = 未启用）；`New` 签名不变（6 处调用方零改动），新增 `SetQuotaGate` 由 main.go 装配；`checkQuota` 插在 `Chat`（service.go:225）与 `ChatStream`（service.go:483）的 `beginTurn` 幂等重放分支之后、`prepareTurn` 之前——重放 `return replay` 在检查点之前，天然满足 D7；`Resume` 不检查（恢复的是已准入回合，属进行中回合，spec D5）。
- `cmd/server/main.go`：`cfg.Quota.Enabled` 时装配 gate，`Usage` 闭包直连 `st.SumModelCallUsage`，logger 注入 gate，启动记 Info。
- 单测 `quota_test.go`（10 例）：disabled/双零/nil-usage 放行；token 超限、cost 超限、双超限各维度字段正确；daily 窗口 `[day_start, day_end)` 与 `ResetAt` 精确断言；无界窗口 `ResetAt=nil`；usage 出错 fail open 且有 Warn 日志（注入 text handler 断言）；错误消息格式。
- 集成测试 `quota_integration_test.go`（7 例，真 store 账本）：超限新回合被拒且 **chatter 零调用**（拒在模型前）；`TestQuotaGateBlocksNewTurnButNotReplay` 同时验证拒绝与幂等重放绕过（重放返回同一 MessageID）；cost 维度超限；daily 窗口昨日用量不计、今日通过；usage 出错端到端 fail open（chatter 被调用）；nil gate 不拦截；流式拒绝返回 `ErrQuotaExceeded` 且发 `error` 事件、chatter 零调用。
- 验证：`go test ./...` 527 passed / 10 packages，`go vet ./...` 干净，gofmt 无差异。

## Comments
