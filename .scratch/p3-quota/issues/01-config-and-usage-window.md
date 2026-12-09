# 01: 配额配置与用量聚合查询

**Spec:** [P3 配额](../spec.md)

**What to build:** `quota` 配置段（`enabled`、`token_limit`、`cost_limit_micros`、`period`），与 `model_calls` 窗口聚合查询。

**Blocked by:**

**Status:** resolved

- [x] `internal/config` 新增 `Quota` 段：`enabled`（默认 false）、`token_limit`（>0 必填当 enabled）、`cost_limit_micros`（同左，二者至少一个）、`period`（`none`/`daily`，默认 `none`）。YAML 与 env 均可覆盖；负数、未知 period、enabled 但无任何 limit → 启动失败并指出具体项。
- [x] `internal/store` 新增窗口聚合：按 `model_calls.started_at ∈ [from, to)` 聚合 `SUM(total_tokens)` 与 `SUM(cost_micros)`（COALESCE 0，unpriced 按 0，对应 spec D1）；返回 `{tokens, cost_micros, model_calls}`。零行返回零值。
- [x] 单元测试：配置校验全矩阵（合法/负数/未知 period/缺 limit）；聚合查询（空表、单行、跨窗、unpriced=0）。
- [x] `go test ./internal/config ./internal/store`、`go vet` 通过。

## Answer

实现并验证完成：

- `internal/config/config.go` 新增 `QuotaConfig`（`enabled`/`token_limit`/`cost_limit_micros`/`period`），`Config.Quota` 挂在 `rate_limit` 之后；`setDefaults` 设 `enabled=false`、`period="none"`、双 limit 为 0；`applyEnv` 支持 `QUOTA_ENABLED`/`QUOTA_TOKEN_LIMIT`/`QUOTA_COST_LIMIT_MICROS`（复用 `envBool`/`envInt64`）与 `QUOTA_PERIOD`（纯字符串覆盖，非法值交给校验报错）。`validateQuota`：disabled 直接放行（limits 被忽略是合法状态）；enabled 时负 limit、双 limit 同缺、period 不在 {none, daily} 启动失败，period 会归一化为小写。
- `internal/store/telemetry.go` 新增 `SumQuery{From, To}` 与 `UsageTotals{TotalTokens, CostMicros, ModelCalls}`，`SumModelCallUsage` 单查询聚合，窗口语义 `[from, to)`（`>= from` 且 `< to`），零 From/To 无界——与现有 `AggregateModelCalls` 的 `<= to` 闭区间不同，此处右开是为了「当天窗口」不把次日 0 点调用算进来。unpriced 行 `cost_micros` 为 NULL，`SUM` 天然跳过，等价按 0 计入（spec D1）。
- config 测试：`TestLoadQuotaDefaults`、`TestLoadParsesQuota`、`TestQuotaEnvOverrides`、`TestValidateQuota`（负 token/负 cost/双缺/未知 period 四例）、`TestValidateAllowsQuotaDisabledByDefault`。store 测试：`TestSumModelCallUsageWindow` 覆盖无界、窗口（含 `to` 边界排除）、unpriced 计 token 不计金额、空窗口零值。
- `config.yaml` 补 quota 段注释（中文，说明微元单位与 unpriced 口径）；`.env.example` 补四个 `QUOTA_*` 示例。
- 验证：`go build ./...`、`go test ./internal/config ./internal/store` 82 passed、`go vet` 干净。

## Comments
