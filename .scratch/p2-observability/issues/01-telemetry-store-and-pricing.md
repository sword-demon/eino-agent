# 01: 遥测表与计价基础

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 在 `internal/store` 里加 `model_calls` 与 `spans` 两张表（GORM 模型 + AutoMigrate + 索引）和基础仓储方法；在 `internal/config` 里加 `telemetry` 与 `pricing` 配置块与校验；新建 `internal/telemetry/cost.go`，实现价格表解析与「token 用量 → 整数微元」的纯函数计价。本 ticket 不接 Eino 回调、不写 span。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] `ModelCall`、`Span` 模型按 spec 建表，索引齐全；`AutoMigrate` 覆盖新表，旧库升级不丢数据。
- [x] 仓储方法：批量写模型调用（事务）、批量写 span（事务）、按 turn/会话查询、按模型/Agent/会话聚合、按时间删除。
- [x] 配置：`telemetry.service_name`（默认 `eino-agent`）、`retention_days`（默认 30，`>=0`）、`otlp_trace_endpoint`（空或合法 http/https URL）；`pricing.currency`（默认 CNY）、`version`、`models[]`（name 唯一、单价非负；有 models 必须有 version）。
- [x] 计价：`cached` 计入命中价，`prompt-cached`（负数夹 0）计入未命中价，`completion` 计入输出价，四舍五入到 `int64` 微元；未配置的模型返回未定价。
- [x] 单元测试覆盖：命中/未命中拆分、取整、负数夹 0、未定价、缺失 version、重复模型名、负价格、非法 URL、`retention_days=0`。
- [x] `go test ./...`、`go vet ./...` 通过；新代码覆盖率不低于 80%。

## Answer

## Answer

实现并验证完成：

- 新增 `internal/store/telemetry.go`：`ModelCall`、`Span` 两个 GORM 模型（含 spec 的全部列与六个索引），`Open` 的 `AutoMigrate` 已覆盖新表；提供单事务批量写（`SaveTelemetry`）、按 turn/会话/trace 查询、按 model/agent/session 聚合、按时间删除。
- 新增 `internal/telemetry/cost.go`：`PriceTable` 负责价格表校验与「命中/未命中/输出」三段计价，结果四舍五入为整数微元；未知模型与 nil 表返回未定价。
- `internal/config` 新增 `telemetry`（service_name / retention_days / otlp_trace_endpoint）与 `pricing`（currency / version / models）配置块及默认值；价格校验委托 `telemetry.NewPriceTable`，避免 YAML 形状与运行时价格表漂移（沿用 `egress.New` 的既有做法）。
- 测试：`internal/telemetry/cost_test.go`、`internal/store/telemetry_test.go`、`internal/config/config_test.go` 覆盖 ticket 要求的全部用例；额外覆盖跨重启与「旧库缺表」的 AutoMigrate 升级、事务回滚、span attributes 归一化。
- 验证（本地）：`go test ./...` 全绿；`go vet ./...` 通过；`go test -race ./internal/store ./internal/telemetry ./internal/config` 通过；覆盖率 telemetry 90.0%、store 87.4%、config 85.6%。
- 实现中的两处明确化（已同步 spec）：`cached` 上限夹到 `prompt`（不能按超过实际输入的 token 计费）；span 的 `agent/model/tool` 用空字符串表示不适用，`attributes` 默认 `{}` 并校验 JSON。
