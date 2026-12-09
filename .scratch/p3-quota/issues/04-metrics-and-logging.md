# 04: metrics 与日志

**Spec:** [P3 配额](../spec.md)

**What to build:** `quota.rejected_total` 指标与超限 Warn 日志。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `internal/telemetry/metrics.go` 新增 `quota.rejected_total` Int64Counter，label `scope`（当前恒为 `global`，spec D2）。
- [ ] 超限拒绝时记 Warn 日志：`quota exceeded`，含 scope、period、limit、observed、（daily 时）reset_at。
- [ ] 指标记录失败不影响拒绝响应（复用 P2 失败隔离模式：只记日志）。
- [ ] 集成测试：触发一次拒绝后 `/metrics` 可抓到 `quota_rejected_total{scope="global"} >= 1`；日志含关键字段。
- [ ] `go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
