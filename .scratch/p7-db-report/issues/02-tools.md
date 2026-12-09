# 02: db_schema / db_query 工具

**Spec:** [P7 db_report](../spec.md)

**What to build:** 把 `internal/report` 的查询核心包装成两个 Eino 工具，接入统一事件与错误信封。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/report/tool.go`：`NewTools(r *Reporter) ([]einoTool.InvokableTool, error)` 返回 `db_schema`（无参数）与 `db_query`（`{"sql": "..."}`，jsonschema 描述要求先查 schema）；两者都用 `tool.NewObserved` 包装，tool_call/tool_result 事件与内置工具一致。
- [x] 失败语义：空 SQL / 校验拒绝 → 400 错误信封；执行/扫描失败 → 500 错误信封；均以结果 JSON 返回模型，不返回 Go error 中断 Agent run。
- [x] `db_query` 工具描述写明：只允许单条 SELECT、最多 200 行、超时 5 秒、先调用 db_schema 了解表结构。
- [x] 单元测试：`db_schema` 返回表清单；`db_query` 正常查询；写语句/多语句得到 400 信封；坏 JSON 参数降级；观测事件含 tool_call 与 tool_result。

## Answer

**实现**（`internal/report/tool.go`，~100 行）：

- `NewTools(reporter)`：nil reporter fail fast；`utils.InferTool` 生成两个工具——`db_schema`（输入 `schemaArgs{}` 空对象）与 `db_query`（输入 `queryArgs{SQL}`，jsonschema 要求先调用 db_schema）；描述写明「仅单条 SELECT、最多 200 行、超时 5 秒」。
- 失败语义：`Query` 返回的错误按 `errors.Is(err, ErrInvalidQuery)` 分 400 / 其余 500，`tool.Redact` 后装入结果 JSON；`Schema` 失败一律 500；函数始终返回 `(result, nil)`，由模型读信封重试。
- 观测：两工具都经 `tool.NewObserved` 包装；`observed` 会把坏 JSON 参数等运行错误转成 500 信封（不中断 run），并保证 tool_call/tool_result 事件与内置工具同形。

**测试**：6 例（累计 13 例）——db_schema 表清单（model_calls/2 行）、db_query 正常查询列与行、写语句与多语句 400 信封、坏 JSON 自动 500 信封、nil reporter fail fast、两工具的 tool_call+tool_result 事件内容。`internal/report` 覆盖率 84.4%。

## Comments
