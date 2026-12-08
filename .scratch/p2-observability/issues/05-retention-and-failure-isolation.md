# 05: 留存清理与失败隔离

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 启动时与每 24 小时清理过期的 `model_calls`/`spans`（`retention_days=0` 跳过）；验证并加固「遥测故障不影响对话」：flush 失败、OTLP 导出失败、指标记录失败都只记日志，HTTP/SSE 结果不变。

**Blocked by:** 01, 02

**Status:** ready-for-agent

- [ ] 清理任务：启动时执行一次，之后每 24 小时执行；按 `started_at < now - retention_days` 删除两张表；`retention_days=0` 不清理；日志记录删除行数与耗时。
- [ ] 清理与优雅退出协作：退出时停止定时器，不阻塞关闭。
- [ ] flush 失败隔离：注入失败写入后，`/api/chat` 与流式回合仍成功，`done` 正常返回；错误只出现在日志。
- [ ] OTLP 导出失败（端点不可达）不影响启动和请求，只记日志。
- [ ] 配置校验失败（负 `retention_days`、非法 OTLP URL、缺失 `pricing.version`、重复模型名、负价格）启动即失败并指出具体项。
- [ ] 单元测试：截止时间计算、0 = 不清理、只删过期行、清理失败不 panic；集成测试：失败隔离路径。
- [ ] `go test ./...`、`go vet ./...` 通过。

## Answer
