# 05: 文档、ADR-0007 与整体验收

**Spec:** [P7 db_report](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** ready-for-agent

- [ ] `README.md`：新增「数据库报表（db_report）」小节（只读 SQL 的工作方式、安全边界、示例问题）；目录段补 `internal/report/`；「P1 不包含」移除数据库报表子 Agent（保留 JWT、etcd、前端等）。
- [ ] `GLOSSARY.md`：补 **数据库报表（DB Report）** 词条（子 Agent 组）。
- [ ] `docs/adr/0007-db-report-readonly-sqlite.md`：记录 D1（SQLite 替代 MySQL 的理由）、D2（只读双保险 + 语句校验）、D3（两段式工具）、D4（工具只挂 db_report）。
- [ ] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved`（先跑整体核对再改状态，Acceptance 复选框一并勾上）。

## Answer

## Comments
