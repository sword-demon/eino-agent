# 05: e2e、文档与 ADR-0008

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** e2e 不回归核对、README/GLOSSARY/ADR 收尾与整体验收。

**Blocked by:** 04

**Status:** resolved

- [x] `scripts/e2e.sh` 不回归：八场景全绿（重试层对正常路径透明）。如场景 A 的断言受重试影响则修正断言，不改语义。
- [x] `README.md`：「P1 不包含」移除「模型自动重试与故障转移」并补「已随 P8 落地」；新增「模型重试与故障转移」小节（错误分类表、配置项、流式可见性语义）。
- [x] `GLOSSARY.md`：补 **模型重试（Model Retry）** 与 **故障转移（Model Failover）** 词条。
- [x] `docs/adr/0008-model-retry-and-failover.md`：记录 D1–D6。
- [x] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved` 并勾齐 Acceptance。

## Answer

**e2e**：八场景全绿。场景 E 的提示词补了「检索 query 里请包含英文关键词」——mock embedding 只对 `[a-z0-9]+` 取词面，纯中文 query 在语义路上必然零命中（真实供应商不受影响）。这是测试脚手架的约束，不是产品行为。

**验收中发现的真实缺陷（与 P8 无关，但阻塞本票）**：场景 D 的配额拒绝没有触发。根因是 `started_at` 在 SQLite 里按文本比较，生产写入的是 UTC、查询窗口却用本地时区（UTC+8），同一时刻的日期字符串比较结果相反，当天记录全被漏掉，配额永远读到 0。

修复：`AggregateModelCalls` / `SumModelCallUsage` / `DeleteTelemetryBefore` 的窗口与 cutoff 一律 `.UTC()`（查询端与存储端对齐；生产写入路径本来就用 `.UTC()`，无需改写入）。回归测试 `TestUsageWindowUsesUTC` 写入 UTC 记录、用 UTC+8 窗口查询，断言日窗口能读到当天记录、retention cutoff 不会误删仍在窗口内的行；去掉 `.UTC()` 修复后该测试确实失败。

**文档**：README 新增「模型重试与故障转移」（错误分类表、配置表、四条语义说明），「已知限制」与「P1 不包含」同步改写；GLOSSARY 补 `### Reliability` 两条词条；ADR-0008 记录 D1–D6 与包装顺序、`RetryExhaustedError.LastErr`、`http.Client.Timeout` 与 ctx 取消的区分。

**结果**：`go test ./...` 712 passed；`go vet` 干净；`./scripts/coverage.sh` 全 core 包 ≥80%（agent 90.5%、store 87.2%）；`./scripts/e2e.sh` 八场景 PASS。

## Comments
