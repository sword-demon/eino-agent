# 01: 配额配置与用量聚合查询

**Spec:** [P3 配额](../spec.md)

**What to build:** `quota` 配置段（`enabled`、`token_limit`、`cost_limit_micros`、`period`），与 `model_calls` 窗口聚合查询。

**Blocked by:**

**Status:** ready-for-agent

- [ ] `internal/config` 新增 `Quota` 段：`enabled`（默认 false）、`token_limit`（>0 必填当 enabled）、`cost_limit_micros`（同左，二者至少一个）、`period`（`none`/`daily`，默认 `none`）。YAML 与 env 均可覆盖；负数、未知 period、enabled 但无任何 limit → 启动失败并指出具体项。
- [ ] `internal/store` 新增窗口聚合：按 `model_calls.started_at ∈ [from, to)` 聚合 `SUM(total_tokens)` 与 `SUM(cost_micros)`（COALESCE 0，unpriced 按 0，对应 spec D1）；返回 `{tokens, cost_micros, model_calls}`。零行返回零值。
- [ ] 单元测试：配置校验全矩阵（合法/负数/未知 period/缺 limit）；聚合查询（空表、单行、跨窗、unpriced=0）。
- [ ] `go test ./internal/config ./internal/store`、`go vet` 通过。

## Answer

待实现

## Comments
