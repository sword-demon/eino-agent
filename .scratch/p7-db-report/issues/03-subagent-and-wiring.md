# 03: db_report 子 Agent、配置与装配

**Spec:** [P7 db_report](../spec.md)

**What to build:** `db_report` 子 Agent 的 instruction、配置项与 main.go 装配。

**Blocked by:** 02

**Status:** resolved

- [x] `internal/agent/prompts.go`：`DBReportInstruction`——只读报表助手，先 `db_schema` 看表结构，再 `db_query` 写单条 SELECT；输出 Markdown 报表（标题、数据表格、结论）；金额微单位换算；不编造数据（以查询结果为准）。
- [x] `internal/agent/agent.go`：`subAgentInstruction` 增加 db_report 描述与路由规则（数据统计/用量成本/报表类问题必须调用 db_report）。
- [x] `internal/config/config.go`：`AgentConfig.DBReportMaxIterations`（`db_report_max_iterations`），默认 10，`AGENT_DB_REPORT_MAX_ITERATIONS` 覆盖，>0 校验；配置测试同步。
- [x] `cmd/server/main.go`：打开 `report.Open(cfg.SQLite.Path)`（失败启动报错）、构造 DB 工具、注册第三个 `agent.SubAgent{Name: "db_report", ...}`（工具仅 db_schema/db_query）、`defer reporter.Close()`；启动日志一行。
- [x] 单元测试：配置默认/覆盖/校验；装配 helper（如 `openReport`）在临时库上返回两个工具。

## Answer

**实现**：

- `internal/agent/prompts.go`：`DBReportInstruction` 固定工作流——先 `db_schema` 再单条 SELECT；只读声明；聚合 + LIMIT（单次最多 200 行）；`cost_micros` 微单位换算（1 元 = 1,000,000）；Markdown 报表（标题/表格/结论）；无数据时明确说明。`prompts_test.go` 固化关键短语。
- `internal/agent/agent.go`：`subAgentInstruction` 加入 db_report（"查询本服务数据库并生成数据报表"）与路由规则——「数据统计、用量/成本分析或数据库报表 → 必须调用 db_report」。同时修正 `readToolInstruction` 注入条件：只对工具集里真的含有 `project_scan`/`project_search`/`read_files` 的子 Agent 追加，DB-only 的 db_report 不再被灌输 workspace 工具说明。
- `config.yaml` / `.env.example` 补 `db_report_max_iterations` 示例（默认 10）。
- `internal/config/config.go`：`AgentConfig.DBReportMaxIterations` 默认 10，env `AGENT_DB_REPORT_MAX_ITERATIONS`，>0 校验；三处配置测试同步（默认 10 / env=6 / YAML=6 / 0 报错）。
- `cmd/server/main.go`：新增 `openReport(dbPath)` helper（`report.Open` → `report.NewTools` → `[]einoTool.BaseTool` 转换，构造失败 close 回收）；`run()` 中打开 reporter 并 `defer Close`，日志 `db_report sub-agent enabled`；第三个子 Agent `db_report` 只挂这两个 DB 工具，与共享 `subAgentTools` 完全隔离（D4）。
- `cmd/server/report_test.go`：临时迁移库上 `openReport` 返回 db_schema/db_query 两个工具；缺库文件 fail fast。

**验证**：`go test ./internal/config ./internal/agent ./cmd/server` 106 passed；全仓 `go test ./...` 665 passed，vet 干净。

## Comments
