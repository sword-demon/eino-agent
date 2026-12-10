# 03: 限流拒绝指标

**Spec:** [P10 按用户限流](../spec.md)

**What to build:** 新增 `rate_limit.rejected` 计数器（导出 `rate_limit_rejected_total`），标签 `scope` 只取 `ip` / `user`，与既有 `quota.rejected` 同构；IP 层与用户层拒绝各记一次。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/telemetry`：`rateLimitRejected` 计数器 + `recordRateLimited(ctx, scope)`，描述与 `quota.rejected` 对齐；`Recorder.RecordRateLimited(ctx, scope)` 在 `Recorder` 为 nil 时安全跳过。
- [x] `scope` 取值收敛到 `ip` / `user`（常量或 `if` 兜底），不引入新的标签键。
- [x] `rateLimitMiddleware` / `userRateLimitMiddleware` 接到 `Recorder`（`Deps.Recorder` 透传，允许 nil），拒绝时各记一次；`userRateLimitMiddleware` 的 scope 固定 `user`。
- [x] 集成测试：开启限流 + `Recorder`，IP 层触发一次拒绝后 `/metrics` 含 `rate_limit_rejected_total{scope="ip"}` = 1；用户层同理 `scope="user"`；未拒绝时计数为 0 或不出现。
- [x] 确认 `http_requests_total` 仍按传输状态 `200` 计数，未受影响。

## Answer

**指标**：`internal/telemetry/metrics.go` 新增 `rateLimitRejected`（`meter.Int64Counter("rate_limit.rejected", ...)`），描述与 `quota.rejected` 对齐，导出名为 `rate_limit_rejected_total`；`recordRateLimited(ctx, scope)` 复用 `labelScope`，只接受 `RateLimitScopeIP`/`RateLimitScopeUser` 两个常量，其它值直接丢弃（标签是闭集，不新增键）。`internal/telemetry/recorder.go` 的 `Recorder.RecordRateLimited(ctx, scope)` 与 `RecordQuotaRejected` 同构：`Recorder` 为 nil 时静默返回，指标永远不影响拒绝响应。

**挂点**：`internal/httpx/ratelimit.go` 的共用中间件在 `rejectRateLimited` 之前调 `recorder.RecordRateLimited(c.Request.Context(), scope)`，IP 层 scope 固定 `ip`、用户层固定 `user`，各记一次；`Deps.Recorder` 透传，nil 时无副作用。

**测试**：`internal/httpx/ratelimit_user_integration_test.go`

- `TestRateLimitIPRejectionIncrementsMetric`：`RPS=1/Burst=1`、无认证，第二次请求被拒后 `/metrics` 含 `rate_limit_rejected_total{scope="ip"} 1`，且没有 `scope="user"` 序列；同时断言 `http_requests_total{method="GET",route="/api/version",status="200"} 2`——被限流的响应仍按传输状态 200 计数，未被新指标改动。（`/metrics` 自身也过 IP 桶，所以这次抓取换一个客户端地址 `192.0.2.99:1234`。）
- `TestRateLimitUserRejectionIncrementsMetric`：认证开启、用户桶 `burst=1`，A 第二次被拒后 `rate_limit_rejected_total{scope="user"} 1`，且没有 `scope="ip"` 序列。

**验证**：

```
$ go test ./internal/httpx/ -run "RateLimit"
ok  eino-agent/internal/httpx

$ ./scripts/coverage.sh
eino-agent/internal/telemetry  86.8% (core)
eino-agent/internal/httpx      84.0% (core)
coverage gate passed: all core packages >= 80%
```

## Comments

