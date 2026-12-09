# 05: e2e、文档与 ADR-0008

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** e2e 不回归核对、README/GLOSSARY/ADR 收尾与整体验收。

**Blocked by:** 04

**Status:** ready-for-agent

- [ ] `scripts/e2e.sh` 不回归：八场景全绿（重试层对正常路径透明）。如场景 A 的断言受重试影响则修正断言，不改语义。
- [ ] `README.md`：「P1 不包含」移除「模型自动重试与故障转移」并补「已随 P8 落地」；新增「模型重试与故障转移」小节（错误分类表、配置项、流式可见性语义）。
- [ ] `GLOSSARY.md`：补 **模型重试（Model Retry）** 与 **故障转移（Model Failover）** 词条。
- [ ] `docs/adr/0008-model-retry-and-failover.md`：记录 D1–D6。
- [ ] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved` 并勾齐 Acceptance。

## Answer

## Comments
