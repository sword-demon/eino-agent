# 02: 回合启动配额检查点

**Spec:** [P3 配额](../spec.md)

**What to build:** `beginTurn` 后、模型调用前的配额检查；超限返回 `ErrQuotaExceeded`；幂等重放放行。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `internal/conversation` 新增 quota 检查（独立小类型，如 `quotaChecker`，注入 store 聚合结果）：位置在 `beginTurn` 拿锁并处理幂等重放之后、`prepareTurn`/模型调用之前；`Stream` 与 `Chat` 两条路径都生效。
- [ ] 检查逻辑：token 与金额两个维度任一超限即拒；`period=daily` 时窗口为本地自然日 `[day_start, day_end)`，`none` 为无界窗口（全部历史）；每日窗口的 `reset_at` = 次日 0 点。
- [ ] `ErrQuotaExceeded`（或等价类型）携带 `{scope, period, limit, observed, reset_at?}`，供 HTTP 层组装信封。
- [ ] 幂等重放命中 → 在检查之前放行（spec D7：重放不新增成本，不拒、不重复计数）。
- [ ] 进行中回合不受影响：检查只在回合启动时执行一次（spec D5）。
- [ ] 单元/集成测试：超限拒绝（token 维度、金额维度、daily 窗口边界）；未超限放行；幂等重放绕过检查；检查失败（如 store 错误）时的行为定义并测试——**fail open**（记日志放行，配额是保护机制，故障时不许把服务锁死，对应 spec「遥测故障不影响对话」精神）。
- [ ] `go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
