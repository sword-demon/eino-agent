# 01: MCP 配置段与客户端连接管理

**Spec:** [P5 MCP](../spec.md)

**What to build:** `mcp.servers[]` 配置解析与 `internal/mcp` 客户端封装（连接/拉工具/关闭，失败隔离）。

**Blocked by:** none

**Status:** ready-for-agent

- [ ] `internal/config`：`MCPConfig{Servers []MCPServerConfig}`，每项 `{Name, Transport, Command, Args, URL, Tools, Enabled}`（yaml key：`name/transport/command/args/url/tools/enabled`）；校验——transport 只认 `stdio|http`、name 非空且不重复、stdio 必须有 command、http 必须有合法 URL、enabled 默认 true；`mcp` 段缺省 = 空列表（特性关闭）。
- [ ] `internal/mcp`：`Client` 封装官方 go-sdk——`Connect(ctx, serverCfg)`（stdio 用 `CommandTransport`、http 用 `StreamableClientTransport`，成功后 Initialize）、`ListTools`（拉工具定义，支持 `tools` 白名单过滤）、`Close()`；连接失败返回 error 交上层降级。
- [ ] 失败隔离单元测试：连不存在的 command / 不可达 URL 返回明确 error；进程内起官方 go-sdk streamable HTTP server 的 httptest 集成——连接、ListTools 拿到工具定义。
- [ ] stdio transport 集成测试：用 `go run` 或测试辅助二进制起一个真实子进程 MCP server，走 CommandTransport 全链路。
- [ ] `go test ./internal/config ./internal/mcp`、`go vet` 通过；`internal/mcp` 覆盖率 ≥80%。

## Answer

待实现

## Comments
