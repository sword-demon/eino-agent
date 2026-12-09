# 02: 工具桥接与前缀命名

**Spec:** [P5 MCP](../spec.md)

**What to build:** MCP 工具 → Eino InvokableTool 桥接、`<server>_<tool>` 前缀、observed 包装。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `internal/mcp`：`BridgeTools(ctx, client, serverName, whitelist)`——调 `officialmcp.GetTools`，把每个 `tool.BaseTool` 断言为 `tool.InvokableTool`（断言失败的记 Warn 跳过，不阻塞其他工具），套 `observed{InvokableTool, name: "<server>_<orig>"}` 返回。
- [ ] 前缀命名：工具名 = `<serverName>_<原工具名>`；跨 server 同名工具经前缀后不冲突（测试钉住）；原工具名与 server 来源写进工具描述开头（`[MCP:serverName] 原始描述...`），模型可见来源。
- [ ] 调用透传：桥接工具被调用时参数原样转发 MCP server，结果（含 `isError` 形态的 MCP 错误结果）转成与内置工具一致的字符串结果——MCP 层错误不 panic、不 error 出 Agent run（返回错误文本结果，spec D4）。
- [ ] 单元测试：前缀生成、同名工具跨 server 不覆盖、非 InvokableTool 跳过、白名单过滤（01 的 ListTools 或本票重复实现，择一收口）；进程内 MCP server 走一次真实 CallTool 断言结果透传。
- [ ] `go test ./internal/mcp`、`go vet` 通过；覆盖率维持 ≥80%。

## Answer

待实现

## Comments
