# 03: Prometheus 指标与 /metrics

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 用 OTel Meter + Prometheus exporter 实现 `/metrics`（Prometheus 文本、不走统一信封），并接上 spec 固定的指标清单：HTTP、回合、模型调用/耗时/token、成本累计、工具调用；同时注册 Go runtime/process 默认指标。

**Blocked by:** 02

**Status:** resolved

- [x] `/metrics` 返回 `text/plain; version=0.0.4`，可直接 curl；启动后即可抓取，不依赖任何外部服务。
- [x] 序列齐全：`http_requests_total`、`http_request_duration_seconds`、`agent_turns_total`、`agent_turn_duration_seconds`、`model_calls_total`、`model_tokens_total`、`model_call_duration_seconds`、`cost_micros_total`、`tool_calls_total`、`tool_call_duration_seconds`，外加 `go_*`/`process_*`。
- [x] `telemetry.Middleware()` 在 Gin 中记录 HTTP span 与 HTTP 指标；`route` 用路由模板（`/api/sessions/:id`），不是真实路径。
- [x] 模型/工具/回合指标在回调事件发生时更新；标签只含 `method,route,status`、`agent,model,status/kind`、`name,status` 等低基数维度，禁止 `session_id`/`user_id`/`trace_id`。
- [x] 指标是进程内状态：重启归零，不落库；`/metrics` 与 `/healthz` 本身不被计入 HTTP 指标（避免自噪声，至少不计 `/metrics`）。
- [x] 集成测试抓取文本，断言约定序列存在、且不含高基数标签；直方图桶合理（秒级）。
- [x] `go test ./...`、`go vet ./...` 通过；新增依赖写入 `go.mod`/`go.sum`。

## Answer

实现并验证完成：

- `internal/telemetry/metrics.go` 用 OTel Meter + `otelprom` exporter 建 `metrics`：十个固定 instrument（`http.requests`、`http.request.duration`、`agent.turns`、`agent.turn.duration`、`model.calls`、`model.tokens`、`model.call.duration`、`cost.micros`、`tool.calls`、`tool.call.duration`），Prometheus exporter 自动补 `_total`/`_seconds` 后缀；`MetricsHandler()` 返回 `promhttp.HandlerFor(r.registry, ...)`，内容类型即 `text/plain; version=0.0.4`。registry 里另注册 `collectors.NewGoCollector()` 与 `collectors.NewProcessCollector()`。
- 标签常量集中在 `labelMethod/labelRoute/labelStatus/labelAgent/labelModel/labelKind/labelName`，注释写明 session/user/trace 标识永不成为标签。`http.go:100` 用 `c.FullPath()` 取路由模板，未匹配路由记为 `unmatched`；`methodLabel` 把白名单外的方法折成 `other`，避免客户端伪造方法撑爆基数。
- `metricsExemptRoutes` = {`/metrics`, `/healthz`}，两者既不建 span 也不计 HTTP 指标（比 ticket 的「至少不计 `/metrics`」更严）；`tracedRoutes` 只含三个对话接口。
- 指标在回调事件处更新：`recordModelCall`（调用数、耗时、三种 token kind、`costMicros` 仅在 >0 时累加）、`recordToolCall`、`recordTurn`、`recordHTTP`；`latencyBuckets` 为秒级 `{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}`。
- 集成测试 `internal/httpx/metrics_integration_test.go` 四个用例：抓取文本断言 `http_requests_total{method,route,status}` 精确值、四个直方图桶序列、`agent_turns_total{status="ok"}`、`model_*`/`cost_micros_total` 精确值、`go_goroutines` 与 `process_cpu_seconds_total` 存在；并反向断言不含 `session_id=`/`trace_id=`/`user_id=`、不含 `route="/healthz"` 与 `route="/metrics"`；另有 `method="other"` 折叠与 `route="unmatched"`、工具调用与路由模板两个用例。`internal/telemetry/recorder_test.go` 覆盖各 instrument 的累加。
- 依赖 `go.opentelemetry.io/otel/exporters/prometheus`、`go.opentelemetry.io/otel/sdk/metric`、`github.com/prometheus/client_golang` 已写入 `go.mod`/`go.sum`。
- 验证：`go test ./...` 500 通过、`go test -race ./...` 通过、`go vet ./...` 干净；`internal/telemetry` 覆盖率 87.4%（门槛 80%）。
