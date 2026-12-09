# P7 db_report：只读数据库报表子 Agent

Status: ready-for-agent

## Problem Statement

P1 的 Out of Scope 里点名了「`db_report` 子 Agent、MySQL 连接、数据库报表工具」，它是原项目清单中除前端、多用户鉴权之外最后一块与 Agent 能力直接相关的拼图。原清单设想连 MySQL 报表库，但本项目不引入任何外部数据服务（与 P4 拒绝 Milvus 同一理由）：clone 下来就能跑。而本服务自己的 SQLite 恰好已经装着最有报表价值的数据——会话、消息、模型调用、Span、RAG 分块——这为 Text2SQL 提供了真实且零依赖的数据集。

要解决三件具体的事：

1. **只读查询能力**：把自然语言的数据问题翻译成 SQL（Text2SQL），查询本服务的 SQLite 并拿到结构化结果。
2. **安全边界**：模型生成的 SQL 是外部输入，绝不能写库——只读连接、仅单条 SELECT、危险语句拒绝、行数与时间上限。
3. **子 Agent 与路由**：新增第三个子 Agent `db_report` 承载报表任务；SQL 工具只挂它，主 Agent 按问题类型路由，其余子 Agent 不受影响。

## Solution

新增 `internal/report` 深模块（与 `internal/skill` 同构：能力包 + 工具 + 装配）：

- **只读查询核心**：`report.Open(path, Options)` 用独立 `database/sql` 连接以只读模式打开同一个 SQLite 文件（`mode=ro` DSN + `PRAGMA query_only=ON` 双保险）；`Schema(ctx)` 列出用户表、列、行数；`Query(ctx, sql)` 校验后执行单条 SELECT。
- **工具**：`db_schema`（无参数，返回表结构）与 `db_query`（参数 `{"sql": "..."}`，返回列名 + 行数组 + `truncated`）；均经 `tool.NewObserved` 输出 tool_call/tool_result 事件；失败以错误信封返回模型，不中断 Agent run。
- **子 Agent**：`db_report`（instruction 固定「先 db_schema 后 db_query、输出 Markdown 报表」的工作流）；工具集只有两个 DB 工具，与 workspace/RAG/MCP/Skills 工具隔离。
- **配置**：`agent.db_report_max_iterations`（默认 10）与 `AGENT_DB_REPORT_MAX_ITERATIONS` 环境变量。

## User Stories

1. 作为代码学习者，我希望问「最近哪些模型用得最多、花了多少 token」时，主 Agent 自动交给 `db_report` 子 Agent 查库并用 Markdown 表格回答，以便体验 Text2SQL 的完整链路。
2. 作为代码学习者，我希望 `db_report` 先能自己看到真实的表结构（`db_schema`），以便不需要我手写 schema 提示词。
3. 作为代码学习者，我希望模型即使尝试 `DELETE`/`DROP`/多语句注入也写不进数据库，以便放心把 SQL 生成交给模型。
4. 作为代码学习者，我希望报表子 Agent 的每次查询都以 tool_call/tool_result 出现在 SSE 流里，以便观察它到底执行了什么 SQL。

## Decisions

- **D1 数据源 = 本服务 SQLite，不做 MySQL 连接**：原清单的 MySQL 是外部依赖，违背「clone 下来就能跑」；本服务 SQLite 已有会话与遥测全量数据，是现成且有业务含义的报表数据集。学习目标（自然语言 → SQL → 报表）不变，换数据源不换问题。
- **D2 只读双保险 + 语句白名单校验**：连接层 `mode=ro` + `PRAGMA query_only=ON` 封死写路径；语句层要求首词是 `SELECT`/`WITH`、拒绝多语句（`;`）、拒绝 `INSERT/UPDATE/DELETE/DROP/ALTER/CREATE/REPLACE/ATTACH/DETACH/PRAGMA/VACUUM/REINDEX/ANALYZE` 关键词与 `sqlite_master` 等系统表。连接层是硬保证，语句层负责给出清晰的拒绝原因。
- **D3 两段式工具（db_schema + db_query）而非静态 schema 提示词**：表结构属于运行时可查询事实，工具返回的永远是真实 schema（迁移后自然同步）；也避免把所有列名塞进提示词。
- **D4 db_report 是第三个子 Agent，DB 工具不共享**：`db_schema`/`db_query` 只进 `db_report` 的工具集；repo_analyzer/project_qa 不持有 SQL 能力，主 Agent 也不直接持有——权限按能力最小化。
- **D5 报表即回答**：结果以对话内 Markdown 表格 + 结论交付；不落文件、不加报表端点、不做图表渲染（前端属另一阶段）。

## Acceptance

- [ ] `internal/report`：`Open` 只读打开（`mode=ro` + `query_only`）；`Schema` 返回用户表/列/行数；`Query` 仅接受单条 SELECT/WITH，拒绝写语句与系统表，最多 200 行、单元格超 300 字符截断、查询超时 5s（可由 Options 覆盖）。
- [ ] `db_schema` / `db_query` 工具：经 observed 包装产生 tool_call/tool_result 事件；参数与执行失败返回错误信封（400/500），不返回 Go error 中断 run。
- [ ] `db_report` 子 Agent 注册：instruction 固定先 schema 后 query、输出 Markdown 报表；工具集仅 DB 两件套；主 Agent 提示词包含 db_report 路由规则。
- [ ] 配置 `agent.db_report_max_iterations`（默认 10、>0 校验、env 覆盖）。
- [ ] 集成测试：真实 SQLite 上 Schema/Query/写拒绝/多语句/行数上限/超时；工具信封与事件。
- [ ] `go test ./...`、`go vet` 通过；`internal/report` 覆盖率 ≥80%。
- [ ] e2e（真实 Key）：预置一条标记 model_calls 记录 → 对话让 `db_report` 统计各模型调用次数 → 流里有 `db_schema`/`db_query` 的 tool_call 与 tool_result、回答含标记记录与 Markdown 表格。
- [ ] README「P1 不包含」移除数据库报表子 Agent；GLOSSARY 补词条；ADR-0007 记录 D1/D2/D3/D4。

## Out of Scope

- MySQL 连接与外部报表库（D1）
- 任何写操作（INSERT/UPDATE/DELETE/DDL）——永远不做
- 表级/列级权限白名单（数据即本服务自有数据，只读连接兜底；如多用户上线需最小权限，另起 spec）
- 完整 SQL AST 解析器（词法校验 + 只读连接已够，YAGNI）
- 报表文件导出、图表渲染、`/api/reports` 端点、历史报表持久化（D5）
- 前端报表页面
