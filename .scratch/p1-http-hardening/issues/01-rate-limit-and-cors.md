# 01: 令牌桶限流与 CORS

**Spec:** [P1 HTTP 加固](../spec.md)

**What to build:** 为 `/api/*` 增加按客户端 IP 的令牌桶限流：超过突发容量返回 `code=429` 与 `Retry-After`，`/healthz` 和 `OPTIONS` 预检豁免；增加可配置 CORS：允许源收到 `Access-Control-Allow-*` 头，预检返回 204，未授权源不返回 CORS 头。配置支持 YAML 与环境变量，非法值启动失败。

**Blocked by:** 无

**Status:** resolved

- [x] 令牌桶按客户端 IP 隔离，按 RPS 持续补充、受 burst 上限约束。
- [x] 超限响应 HTTP 200、`code=429`、带 `Retry-After`；`trace_id` 正常。
- [x] `/healthz` 与 `OPTIONS` 预检不消耗令牌。
- [x] CORS 仅对配置的源返回头；预检返回 204 与允许的方法/头/缓存时长；通配符与凭据组合被配置校验拒绝。
- [x] YAML 默认值与 `RATE_LIMIT_*`、`CORS_*` 环境变量覆盖生效。
- [x] 单元测试覆盖令牌补充、客户端隔离、空闲桶清理；集成测试覆盖限流、豁免与 CORS 路径。
- [x] README、`config.yaml`、`.env.example` 同步更新。

## Answer

- `internal/httpx/ratelimit.go`：互斥锁保护的每 IP 令牌桶，连续补充、突发上限、空闲满桶定期清理；中间件豁免 `/healthz` 与 `OPTIONS`。
- `internal/httpx/cors.go`：精确源匹配、通配符、凭据、预检 204、`Vary: Origin` 与 `X-Request-ID` 暴露。
- `internal/httpx/router.go`：CORS 在限流之前装配，仅在配置允许源或启用限流时注册。
- `internal/config/config.go`：`rate_limit` / `cors` 配置块、环境变量覆盖与启动校验。
- 验证：`go test ./...` 255 个测试通过；`go test -race ./internal/httpx` 79 个测试通过；`go vet ./...` 通过。
