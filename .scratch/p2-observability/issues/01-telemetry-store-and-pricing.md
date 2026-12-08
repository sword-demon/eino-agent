# 01: 遥测表与计价基础

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 在 `internal/store` 里加 `model_calls` 与 `spans` 两张表（GORM 模型 + AutoMigrate + 索引）和基础仓储方法；在 `internal/config` 里加 `telemetry` 与 `pricing` 配置块与校验；新建 `internal/telemetry/cost.go`，实现价格表解析与「token 用量 → 整数微元」的纯函数计价。本 ticket 不接 Eino 回调、不写 span。

**Blocked by:** None (can start immediately)

**Status:** ready-for-agent

- [ ] `ModelCall`、`Span` 模型按 spec 建表，索引齐全；`AutoMigrate` 覆盖新表，旧库升级不丢数据。
- [ ] 仓储方法：批量写模型调用（事务）、批量写 span（事务）、按 turn/会话查询、按模型/Agent/会话聚合、按时间删除。
- [ ] 配置：`telemetry.service_name`（默认 `eino-agent`）、`retention_days`（默认 30，`>=0`）、`otlp_trace_endpoint`（空或合法 http/https URL）；`pricing.currency`（默认 CNY）、`version`、`models[]`（name 唯一、单价非负；有 models 必须有 version）。
- [ ] 计价：`cached` 计入命中价，`prompt-cached`（负数夹 0）计入未命中价，`completion` 计入输出价，四舍五入到 `int64` 微元；未配置的模型返回未定价。
- [ ] 单元测试覆盖：命中/未命中拆分、取整、负数夹 0、未定价、缺失 version、重复模型名、负价格、非法 URL、`retention_days=0`。
- [ ] `go test ./...`、`go vet ./...` 通过；新代码覆盖率不低于 80%。

## Answer
