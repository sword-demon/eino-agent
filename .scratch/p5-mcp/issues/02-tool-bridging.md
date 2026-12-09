# 02: 工具桥接与前缀命名

**Spec:** [P5 MCP](../spec.md)

**What to build:** MCP 工具 → Eino InvokableTool 桥接、`<server>_<tool>` 前缀、observed 包装。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/mcp`：`BridgeTools(ctx, client, serverName, whitelist)`——调 `officialmcp.GetTools`，把每个 `tool.BaseTool` 断言为 `tool.InvokableTool`（断言失败的记 Warn 跳过，不阻塞其他工具），套 `observed{InvokableTool, name: "<server>_<orig>"}` 返回。
- [x] 前缀命名：工具名 = `<serverName>_<原工具名>`；跨 server 同名工具经前缀后不冲突（测试钉住）；原工具名与 server 来源写进工具描述开头（`[MCP:serverName] 原始描述...`），模型可见来源。
- [x] 调用透传：桥接工具被调用时参数原样转发 MCP server，结果（含 `isError` 形态的 MCP 错误结果）转成与内置工具一致的字符串结果——MCP 层错误不 panic、不 error 出 Agent run（返回错误文本结果，spec D4）。
- [x] 单元测试：前缀生成、同名工具跨 server 不覆盖、非 InvokableTool 跳过、白名单过滤（01 的 ListTools 或本票重复实现，择一收口）；进程内 MCP server 走一次真实 CallTool 断言结果透传。
- [x] `go test ./internal/mcp`、`go vet` 通过；覆盖率维持 ≥80%。

## Answer

实现并验证完成：

- **observed 导出（`internal/tool.NewObserved`）**：票面直接套 `observed{...}`，但该类型是 tool 包私有且 **Emitter 存在 context value 里（私有 key）**——mcp 包若自实现第二套 emit，事件通道会分裂（context key 不互通，SSE 收不到 MCP 工具事件）。所以导出 `NewObserved(invokable, name)` 三行收口，mcp 包依赖 tool 包（tool 不依赖 mcp，无环；与 tool 依赖 rag 的 `KnowledgeRetriever` 方向一致——消费窄接口）。
- **桥接（`internal/mcp/bridge.go`）**：`BridgeTools(ctx, client, whitelist, logger)` 调 `officialmcp.GetTools`（白名单由 `Config.ToolNameList` 原生支持——01 票 `Client.ListTools` 留作 03 票状态端点的展示查询，过滤不重复实现）；`BaseTool` 断言 `InvokableTool` 失败记 Warn（含 server 与工具名）跳过；每个工具套 `mcpTool` 适配器（前缀名 + 来源头 + 参数 schema 原样透传）再套 `tool.NewObserved`，事件链与内置工具同构。
- **前缀命名（`internal/mcp/mcptool.go`）**：`toolName(server, orig) = server + "_" + orig`；描述头 `[MCP:<server>] <原始描述>`；`Info` 复用 officialmcp 生成的 `ParamsOneOf`（参数 schema 是远端契约，改名不改 schema）。跨 server 冲突测试：http server（calc，add 工具）与 stdio helper（stdio-test，echo 工具）各桥接一次，断言 `calc_add` 与 `stdio-test_echo` 且互不相等。
- **错误降级（spec D4）**：`InvokableRun` 把 MCP 层失败（transport 断、IsError 结果）转成 `{"error":"MCP 工具 <前缀名> 调用失败：...","code":500}` 文本结果、Go error 恒为 nil——Agent run 不中断，模型可读错误自行改道；测试用返回 IsError 的 secret 工具钉住（断言信封 code=500 且不返回 error）。
- **测试（`internal/mcp/bridge_test.go`，4 例）**：白名单过滤（1/2 工具）+ 前缀名 + 来源头 + 真实 CallTool 往返（`{"a":2,"b":3}` → 含 "5"）；跨 server 前缀命名空间；IsError 降级信封；closed client 桥接返回 error（交上层降级）。non-InvokableTool skip 分支在 officialmcp 公共 API 下不可达（恒返回 InvokableTool），防御代码保留、注释说明。
- 验证：`go test ./...` 623 passed / 12 packages、`go vet` 干净、gofmt 无差异、`internal/mcp` 覆盖率 80.6%（≥80%，BridgeTools 主路径 63%——skip 分支不可达所致，已在 Answer 记录）。

## Comments
