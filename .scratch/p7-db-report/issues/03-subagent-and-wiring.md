# 03: db_report 子 Agent、配置与装配

**Spec:** [P7 db_report](../spec.md)

**What to build:** `db_report` 子 Agent 的 instruction、配置项与 main.go 装配。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `internal/agent/prompts.go`：`DBReportInstruction`——只读报表助手，先 `db_schema` 看表结构，再 `db_query` 写单条 SELECT；输出 Markdown 报表（标题、数据表格、结论）；金额微单位换算；不编造数据（以查询结果为准）。
- [ ] `internal/agent/agent.go`：`subAgentInstruction` 增加 db_report 描述与路由规则（数据统计/用量成本/报表类问题必须调用 db_report）。
- [ ] `internal/config/config.go`：`AgentConfig.DBReportMaxIterations`（`db_report_max_iterations`），默认 10，`AGENT_DB_REPORT_MAX_ITERATIONS` 覆盖，>0 校验；配置测试同步。
- [ ] `cmd/server/main.go`：打开 `report.Open(cfg.SQLite.Path)`（失败启动报错）、构造 DB 工具、注册第三个 `agent.SubAgent{Name: "db_report", ...}`（工具仅 db_schema/db_query）、`defer reporter.Close()`；启动日志一行。
- [ ] 单元测试：配置默认/覆盖/校验；装配 helper（如 `openReport`）在临时库上返回两个工具。

## Answer

## Comments
