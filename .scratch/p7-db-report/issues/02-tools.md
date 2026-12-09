# 02: db_schema / db_query 工具

**Spec:** [P7 db_report](../spec.md)

**What to build:** 把 `internal/report` 的查询核心包装成两个 Eino 工具，接入统一事件与错误信封。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `internal/report/tool.go`：`NewTools(r *Reporter) ([]einoTool.InvokableTool, error)` 返回 `db_schema`（无参数）与 `db_query`（`{"sql": "..."}`，jsonschema 描述要求先查 schema）；两者都用 `tool.NewObserved` 包装，tool_call/tool_result 事件与内置工具一致。
- [ ] 失败语义：空 SQL / 校验拒绝 → 400 错误信封；执行/扫描失败 → 500 错误信封；均以结果 JSON 返回模型，不返回 Go error 中断 Agent run。
- [ ] `db_query` 工具描述写明：只允许单条 SELECT、最多 200 行、超时 5 秒、先调用 db_schema 了解表结构。
- [ ] 单元测试：`db_schema` 返回表清单；`db_query` 正常查询；写语句/多语句得到 400 信封；坏 JSON 参数降级；观测事件含 tool_call 与 tool_result。

## Answer

## Comments
