# 01: 只读查询核心（internal/report）

**Spec:** [P7 db_report](../spec.md)

**What to build:** `internal/report` 的只读 SQLite 查询核心：只读连接、schema 盘点、SELECT 校验与执行。

**Blocked by:** —（首票）

**Status:** ready-for-agent

- [ ] `internal/report/report.go`：`Open(path string, opts Options) (*Reporter, error)`——独立 `database/sql` 连接（driver `sqlite`），DSN `file:<path>?mode=ro&_pragma=query_only(1)` + `SetMaxOpenConns(1)`；文件不存在 / 打不开 fail fast。
- [ ] `Options{Timeout, MaxRows, MaxCellChars}` 零值取默认（5s / 200 行 / 300 字符）；`Schema(ctx)` 列出非 `sqlite_%` 用户表的列（name/type/notnull/pk）与行数；`Query(ctx, sql)` 返回 `{columns, rows, row_count, truncated}`，`[]byte` 转字符串、超长单元格截断。
- [ ] SQL 校验（D2）：去尾部一个 `;` 后拒绝其余分号（多语句）、首词必须是 `SELECT` 或 `WITH`、拒绝写操作关键词与 `sqlite_master`/`sqlite_schema` 等系统表；校验失败返回带原因的 error，由工具层转错误信封。
- [ ] 单元测试：真实临时 SQLite 上 Schema 含 `model_calls` 等表、Query 查询行与列正确、`DELETE`/`DROP`/多语句/`sqlite_master` 被拒、行数上限与 `truncated`、单元格截断、超时生效。

## Answer

## Comments
