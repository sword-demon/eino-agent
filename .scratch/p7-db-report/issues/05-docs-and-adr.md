# 05: 文档、ADR-0007 与整体验收

**Spec:** [P7 db_report](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** resolved

- [x] `README.md`：新增「数据库报表（db_report）」小节（只读 SQL 的工作方式、安全边界、示例问题）；目录段补 `internal/report/`；「P1 不包含」移除数据库报表子 Agent（保留 JWT、etcd、前端等）。
- [x] `GLOSSARY.md`：补 **数据库报表（DB Report）** 词条（子 Agent 组）。
- [x] `docs/adr/0007-db-report-readonly-sqlite.md`：记录 D1（SQLite 替代 MySQL 的理由）、D2（只读双保险 + 语句校验）、D3（两段式工具）、D4（工具只挂 db_report）。
- [x] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved`（先跑整体核对再改状态，Acceptance 复选框一并勾上）。

## Answer

**README.md**：新增「数据库报表（db_report）」小节（位置紧跟「Skills（技能注入）」）：text 框图示例（用户问题 → 主 Agent → db_report → db_schema → db_query → Markdown）+ 只读双保险 / 上限 / 隔离三条说明；目录段补 `internal/report/`；「P1 不包含」移除「数据库报表子 Agent」并补「已随 P7 落地」；验收场景章节改名并补场景 H 一行。

**GLOSSARY.md**：子 Agent 词条例子补「数据库报表」；Agents 组新增 **数据库报表（DB Report）** 词条（只读 SQL、服务自身 SQLite、Markdown；工具只挂 db_report）。

**docs/adr/0007-db-report-readonly-sqlite.md**：照 0005/0006 体例。Considered 记录 D1（MySQL 外部依赖 vs 本服务 SQLite 的真实数据集）、D2（只读双保险 + 词法校验 vs AST 解析器）、D3（两段式工具 vs 静态 schema 提示词）、D4（SQL 工具只挂 db_report，readToolInstruction 只给 workspace 子 Agent）、D5（报表即回答）；Consequences 记录读范围无表级白名单（多用户另议）、超时的「返回控制权」语义与私有连接兜底、WAL 并发读、微单位换算。

**整体验收结果**：`go test ./...` 666 passed（14 packages）、`go vet` 干净、`./scripts/coverage.sh` 通过（`internal/report` 83.3% ≥ 80%）、`./scripts/e2e.sh` 八场景全绿（真实 DeepSeek Key，含场景 H：db_schema→db_query→E2E-REPORT-MODEL 表格）。spec.md 已置 `Status: resolved` 并勾齐 8 条 Acceptance。

## Comments
