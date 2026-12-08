# 03: Prometheus 指标与 /metrics

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 用 OTel Meter + Prometheus exporter 实现 `/metrics`（Prometheus 文本、不走统一信封），并接上 spec 固定的指标清单：HTTP、回合、模型调用/耗时/token、成本累计、工具调用；同时注册 Go runtime/process 默认指标。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `/metrics` 返回 `text/plain; version=0.0.4`，可直接 curl；启动后即可抓取，不依赖任何外部服务。
- [ ] 序列齐全：`http_requests_total`、`http_request_duration_seconds`、`agent_turns_total`、`agent_turn_duration_seconds`、`model_calls_total`、`model_tokens_total`、`model_call_duration_seconds`、`cost_micros_total`、`tool_calls_total`、`tool_call_duration_seconds`，外加 `go_*`/`process_*`。
- [ ] `telemetry.Middleware()` 在 Gin 中记录 HTTP span 与 HTTP 指标；`route` 用路由模板（`/api/sessions/:id`），不是真实路径。
- [ ] 模型/工具/回合指标在回调事件发生时更新；标签只含 `method,route,status`、`agent,model,status/kind`、`name,status` 等低基数维度，禁止 `session_id`/`user_id`/`trace_id`。
- [ ] 指标是进程内状态：重启归零，不落库；`/metrics` 与 `/healthz` 本身不被计入 HTTP 指标（避免自噪声，至少不计 `/metrics`）。
- [ ] 集成测试抓取文本，断言约定序列存在、且不含高基数标签；直方图桶合理（秒级）。
- [ ] `go test ./...`、`go vet ./...` 通过；新增依赖写入 `go.mod`/`go.sum`。

## Answer
