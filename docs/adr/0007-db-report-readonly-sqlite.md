# db_report 使用只读 SQLite 而非 MySQL 报表库

P7 把 P1 清单里的 `db_report` 子 Agent 落地为「自然语言 → 单条只读 SQL → Markdown 报表」的能力（`internal/report`）。原清单设想连接 MySQL 报表库；本项目裁决为查询服务自身的 SQLite（`sqlite.path`）——clone 下来就能跑是第一原则（与 P4 拒绝 Milvus 同一理由），且本项目已有会话、消息、模型调用、Span、RAG 分块等真实数据，Text2SQL 的学习目标不变。

## Considered Options

- **MySQL 连接 + 报表库**：原清单方案，但引入外部服务与第二套 schema，违背零依赖验收；本项目自己的数据已足够报表化（D1）。
- **只读双保险 + 词法校验 vs 完整 SQL 解析器**：`mode=ro` + `PRAGMA query_only=ON` 在连接层封死写路径；词法校验（单条 SELECT/WITH、拒绝写关键词与 `sqlite_*` 系统表）只负责给出清晰的拒绝原因。完整 AST 解析器成本高、收益低——只读连接才是硬保证（D2）。词法检查前先剥离字符串字面量与 `--` 注释，避免 `SELECT 'delete'` 这类数据值被误伤。
- **db_schema + db_query 两段式 vs 静态 schema 提示词**：schema 是运行时事实，工具读取永远反映迁移后的真实结构，也避免把所有列名塞进提示词（D3）。
- **SQL 工具只挂 db_report**：权限按能力最小化；repo_analyzer/project_qa 与主 Agent 都不持有 SQL（D4）。因此 `readToolInstruction` 也只注入给携带 workspace 工具的子 Agent，db_report 只看到自己的 DB 工具说明。
- **报表即回答**：不落文件、不做 `/api/reports` 端点、不做图表渲染（D5）。

## Consequences

- **读范围是整个服务库**（含 `chat_messages` 内容）：只读连接保证无写入，但没有表级/列级白名单——单用户学习项目可接受；多用户最小权限需另起 spec。
- **查询超时是「返回控制权」的兜底**：驱动在 `database/sql` 查询路径上丢失 context，每次查询跑在独立只读连接的 goroutine 上，`ctx` 到期立即返回；失控语句在私有连接上自行跑完，不影响主服务库连接。行上限 200 与单元格截断控制进入模型上下文的数据量。
- **SQLite 只读并发**：WAL 模式下报表读不阻塞主写入路径；报表工具串行执行，负载可控。
- **金额展示**：`cost_micros` 为微单位（1 元 = 1,000,000），由 instruction 要求换算为元。
