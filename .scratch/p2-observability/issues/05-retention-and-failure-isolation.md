# 05: 留存清理与失败隔离

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 启动时与每 24 小时清理过期的 `model_calls`/`spans`（`retention_days=0` 跳过）；验证并加固「遥测故障不影响对话」：flush 失败、OTLP 导出失败、指标记录失败都只记日志，HTTP/SSE 结果不变。

**Blocked by:** 01, 02

**Status:** resolved

- [x] 清理任务：启动时执行一次，之后每 24 小时执行；按 `started_at < now - retention_days` 删除两张表；`retention_days=0` 不清理；日志记录删除行数与耗时。
- [x] 清理与优雅退出协作：退出时停止定时器，不阻塞关闭。
- [x] flush 失败隔离：注入失败写入后，`/api/chat` 与流式回合仍成功，`done` 正常返回；错误只出现在日志。
- [x] OTLP 导出失败（端点不可达）不影响启动和请求，只记日志。
- [x] 配置校验失败（负 `retention_days`、非法 OTLP URL、缺失 `pricing.version`、重复模型名、负价格）启动即失败并指出具体项。
- [x] 单元测试：截止时间计算、0 = 不清理、只删过期行、清理失败不 panic；集成测试：失败隔离路径。
- [x] `go test ./...`、`go vet ./...` 通过。

## Answer

实现并验证完成：

- `internal/telemetry/retention.go` 新增 `Retention`：`Run(ctx)` 启动即 `Prune` 一次，之后按 `defaultRetentionInterval = 24h` 的 ticker 循环；`days <= 0` 直接返回（永久保留）。`Prune` 用 `RetentionCutoff(now, days) = now - days*24h` 调 `DeleteTelemetryBefore`，成功记 Info（`model_calls`、`spans`、`cutoff`、`duration`），失败记 Warn 并返回——清理失败永不影响服务；被 `context.Canceled` 打断的清理属于正常退出，不记 Warn。
- `cmd/server/main.go` 在 `signal.NotifyContext` 之后启动清理 goroutine：`defer` 里先 `stopRetention()` 取消 ticker，再最多等 1 秒让在途删除收尾，超时只记一条 Warn。取消在前、等待有界，所以关闭既不会被清理阻塞，清理也不会活过 store。
- 失败隔离的生产代码改动只在 OTLP 导出侧：`internal/telemetry/exporter.go` 新增 `loggingExporter` 包住 `otlptracehttp` exporter，把运行时导出失败写进应用 `slog` 后吞掉（批次处理器默认把导出错误交给 OTel 全局 handler 打到 stderr，绕开应用日志）。span 已经本地落库，采集器挂掉不影响请求或启动。`recorder.FlushTurn` 把 `SaveTelemetry` 错误交回、`conversation.flushTurn` 只 `logger.Warn` 的原设计保持不变。
- 单测 `internal/telemetry/retention_test.go`：截止时间、传给 store 的 cutoff、0 不清理且 `Run` 立即返回、清理失败记 Warn 不 panic、被取消时不记日志、成功日志含行数与耗时、启动一次 + 按 interval 再次触发并在 cancel 后退出。`exporter_test.go` 覆盖导出失败记日志并吞错、取消时保持安静。
- 集成测试 `internal/httpx/telemetry_integration_test.go` 新增 `failingFlush` 规格：只把 recorder 的 store 换成 `brokenTelemetryStore`，查询端点仍接真 store。`TestTelemetryFlushFailureDoesNotChangeChatResult` 断言 HTTP 200 信封、内容、`usage.total_tokens=1100`、`cost.amount_micros=160`，零行落库，且失败确实进了日志；`TestTelemetryFlushFailureDoesNotChangeStream` 断言 `done` 正常、无 `error` 事件，同样断言日志。
- `recorder_test.go` 补 `TestFlushTurnReportsSaveFailureButKeepsSummary`（错误上抛但 summary 保留用量）与 `TestUnreachableOTLPEndpointStillRecordsLocally`；后者把 `Close` 包进 100ms 超时，避免等满 exporter 超时（10s → 0.10s）。
- 配置校验（负 `retention_days`、非法 OTLP URL、缺失/重复模型名、负价格）已由 `config.validateTelemetry`/`validatePricing` 覆盖，`config_test.go` 的 `TestValidateTelemetryAndPricing`、`TestValidateAllowsZeroRetention` 已含全部条目，本轮未改。
- `GLOSSARY.md` 补 **Retention（留存清理）** 词条。
- 验证：`go test ./...` 500 通过、`go vet ./...` 干净；`internal/telemetry` 覆盖率 81.3%（门槛 80%）。
