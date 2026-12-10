# 02: 认证后的用户桶中间件

**Spec:** [P10 按用户限流](../spec.md)

**What to build:** 新增 `userRateLimitMiddleware`，对携带 `auth_user_id` 的请求按 `sub` 计桶；装配顺序改为 `CORS → IP 桶 → 认证 → 用户桶`，用户桶仅在 `RateLimit.Enabled && Auth != nil` 时安装。429 响应与 IP 层共用同一个 helper，不新增字段。

**Blocked by:** 01

**Status:** resolved

- [x] `ratelimit.go` 抽出 `rejectRateLimited(c, retryAfter)`：设 `Retry-After`，返回 HTTP 200 + `code=429` + `message="rate limit exceeded"` + `trace_id`；IP 层与用户层逐字一致。
- [x] `userRateLimitMiddleware(opts RateLimitOptions) gin.HandlerFunc`：读 `c.Get(authUserKey)`，缺失或非字符串时 `c.Next()` 跳过（**不回落** `demo-user`）；命中时用 `userLimits()` 的有效值建桶并按 `sub` 计数。
- [x] `OPTIONS` 与公开路径不建用户桶（认证中间件已放过公开路径，无身份即跳过，不需要额外白名单）。
- [x] `router.go`：IP 桶保持原位（认证之前）；认证中间件之后追加用户桶，条件 `deps.RateLimit.Enabled && deps.Auth != nil`。
- [x] 注释说明两层语义：一个已认证请求消耗 IP 桶与自己的用户桶各一个令牌；两层独立、互不代替。
- [x] 集成测试：`RateLimit{Enabled:true, RPS:100, Burst:100, UserRPS:0.01, UserBurst:1}` + 认证开启，用户 A 第二个请求 429（带 `Retry-After`、`trace_id`），用户 B 仍 200；认证关闭时同一配置下无用户桶、请求全部放行。

## Answer

**中间件**：`internal/httpx/ratelimit.go` 抽出 `rejectRateLimited(c, retryAfter)`（设 `Retry-After`、HTTP 200 + `code=429` + `message="rate limit exceeded"` + `trace_id`），IP 层与用户层共用，响应逐字一致。两层都由 `newRateLimitMiddleware(scope, rps, burst, recorder, keyFunc)` 生成，差异只有 key 与容量：

- `rateLimitMiddleware` 用 `ipBucketKey`（包装既有 `clientKey`，key 仍是 TCP 对端），容量 `RPS`/`Burst`；
- `userRateLimitMiddleware` 用 `userBucketKey` 读 `c.Get(authUserKey)`，缺失或非字符串即 `c.Next()` 跳过，**不回落** `requestUserID(c)`；容量来自 `opts.userLimits()`。

两个中间件各自 `newTokenBucketLimiter` 一次（在 `NewRouter` 时），key 不加前缀。`OPTIONS` 与 `/healthz` 在共用入口直接放行，公开路由本来就拿不到身份，所以用户层不需要额外白名单。

**装配**：`internal/httpx/router.go` 顺序为 `CORS → IP 桶 → 认证 → 用户桶 → handler`：IP 桶保持原位，认证之后追加 `if deps.RateLimit.Enabled && deps.Auth != nil { router.Use(userRateLimitMiddleware(...)) }`。注释写明「一个已认证请求消耗 IP 桶与自己的用户桶各一个令牌，两层独立、互不代替」。

**测试**：`internal/httpx/ratelimit_user_integration_test.go`

- `TestUserRateLimitIsolatesUsers`：`RateLimit{Enabled:true, RPS:100, Burst:100, UserRPS:0.01, UserBurst:1}` + 认证，用户 A 第二次 `code=429` 且带 `Retry-After` / `trace_id` / `message`，用户 B 仍 `code=0`；
- `TestUserRateLimitSkippedWithoutAuth`：同配置下 `Auth=nil`，三次 `/api/sessions` 全 `code=0`（没有用户桶）；
- `TestUserRateLimitSkipsPublicPaths`：`burst=1` 时先打 3 次 `/healthz` + 3 次 `/api/version`，随后第一个带令牌的请求仍 `code=0`，证明公开路径不计用户桶。

`internal/httpx/auth_integration_test.go` 的 `newAuthTestRouter` 拆出 `newAuthRouter(t, configure)`，让限流测试注入 `RateLimit`/`Recorder` 而不复制 store/agent 脚手架。

**验证**：

```
$ go test ./internal/httpx/ -run "RateLimit"
ok  eino-agent/internal/httpx

$ go test -race ./internal/httpx
ok  eino-agent/internal/httpx  7.5s
```

手工起实例（认证开启、IP 桶 100/100、用户桶 0.01 rps / burst 2）后：A 前两次 `code=0`，第三次 `{"code":429,"message":"rate limit exceeded","data":null,...}` + `Retry-After: 100`；B `code=0`；无令牌 `code=401`。

## Comments

