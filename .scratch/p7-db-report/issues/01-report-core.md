# 01: 只读查询核心（internal/report）

**Spec:** [P7 db_report](../spec.md)

**What to build:** `internal/report` 的只读 SQLite 查询核心：只读连接、schema 盘点、SELECT 校验与执行。

**Blocked by:** —（首票）

**Status:** resolved

- [x] `internal/report/report.go`：`Open(path string, opts Options) (*Reporter, error)`——独立 `database/sql` 连接（driver `sqlite`），DSN `file:<path>?mode=ro&_pragma=query_only(1)` + `SetMaxOpenConns(1)`；文件不存在 / 打不开 fail fast。
- [x] `Options{Timeout, MaxRows, MaxCellChars}` 零值取默认（5s / 200 行 / 300 字符）；`Schema(ctx)` 列出非 `sqlite_%` 用户表的列（name/type/notnull/pk）与行数；`Query(ctx, sql)` 返回 `{columns, rows, row_count, truncated}`，`[]byte` 转字符串、超长单元格截断。
- [x] SQL 校验（D2）：去尾部一个 `;` 后拒绝其余分号（多语句）、首词必须是 `SELECT` 或 `WITH`、拒绝写操作关键词与 `sqlite_master`/`sqlite_schema` 等系统表；校验失败返回带原因的 error，由工具层转错误信封。
- [x] 单元测试：真实临时 SQLite 上 Schema 含 `model_calls` 等表、Query 查询行与列正确、`DELETE`/`DROP`/多语句/`sqlite_master` 被拒、行数上限与 `truncated`、单元格截断、超时生效。

## Answer

**实现**（`internal/report/report.go` + 测试）：

- `Open`：`sql.Open("sqlite", "file:<path>?mode=ro&_pragma=query_only(1)")`，驱动为已在依赖树里的 `github.com/glebarez/go-sqlite`（GORM 的底层驱动，不新增模块）；`SetMaxOpenConns(1)` 让 `query_only` 对每条语句都生效。缺文件/不可打开在 `Ping` 处 fail fast。
- `Schema`：`sqlite_master` 列非 `sqlite_%` 表（排除内部表），逐表 `PRAGMA table_info` 取列（name/type/notnull/pk）与 `COUNT(*)` 行数；标识符用 `quoteIdent` 双引号转义（名字来自 sqlite_master，不来自模型输入）。
- `Query`：先过 `validateSQL`，再 `context.WithTimeout` 执行；结果按「列名 + 值数组」返回，`[]byte` 转字符串、超过 `MaxCellChars` 的单元格按 rune 截断加 `…`；最多 `MaxRows` 行，多出的行只置 `truncated=true` 不读取。
- `validateSQL`（D2）：去尾部一个分号后拒绝剩余 `;`（多语句）；首词必须 `select`/`with`；拒绝写操作关键词（insert/update/delete/replace/drop/alter/create/attach/detach/pragma/vacuum/reindex/analyze/trigger）；拒绝 `sqlite_master` 等系统表。校验失败包 `ErrInvalidQuery`（工具层据此映射 400）。
- 超时错误判定：`ctx.Err()`/`err` 命中 `context.DeadlineExceeded` 时返回 `query timed out after ...`（驱动 `interruptOnDone` 用 sqlite3_interrupt 实现取消）。

**测试**：6 例全绿——Schema 表/列/行数（真实 GORM 迁移出的 `model_calls`）、Query 列与行、11 种非法 SQL 全部 `ErrInvalidQuery`（含 `WITH ... DELETE`）、合法 `WITH` 与尾分号放行、行数上限与单元格截断、超时（递归 CTE + 10ms）、缺库文件 fail fast。覆盖率 85.0%（`go test -cover`）。

## Comments

## Comments
