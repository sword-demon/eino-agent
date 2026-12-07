# P1 HTTP 加固：令牌桶限流与 CORS

Status: resolved

## 目标

在现有 Gin 服务前增加按客户端 IP 的令牌桶限流与可配置 CORS，不改变既有统一响应信封与 SSE 行为。

## 决策

- 限流使用进程内令牌桶，不引入 Redis 等外部中间件；单实例部署足够。因此当前没有需要 docker-compose 编排的中间件。多副本共享配额时再引入 Redis，并用 docker-compose 编排。
- CORS 默认关闭，只对显式配置的源返回 CORS 头；不默认使用 `*`，避免任意网页驱动本地终端工具。
- 超限沿用项目约定：HTTP 200，响应 `code=429`，附 `Retry-After`。

## 验收

- 超过突发容量的请求返回 `code=429` 与 `Retry-After`；`/healthz` 与 `OPTIONS` 预检不计入。
- 允许的 Origin 收到正确 CORS 头；预检返回 204；未授权 Origin 没有 CORS 头。
- 限流与 CORS 可由 YAML 或环境变量覆盖，非法值启动失败。
- `go test ./...`、`go test -race ./internal/httpx`、`go vet ./...` 通过。
