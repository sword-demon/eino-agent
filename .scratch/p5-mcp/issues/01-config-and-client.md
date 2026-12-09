# 01: MCP 配置段与客户端连接管理

**Spec:** [P5 MCP](../spec.md)

**What to build:** `mcp.servers[]` 配置解析与 `internal/mcp` 客户端封装（连接/拉工具/关闭，失败隔离）。

**Blocked by:** none

**Status:** resolved

- [x] `internal/config`：`MCPConfig{Servers []MCPServerConfig}`，每项 `{Name, Transport, Command, Args, URL, Tools, Enabled}`（yaml key：`name/transport/command/args/url/tools/enabled`）；校验——transport 只认 `stdio|http`、name 非空且不重复、stdio 必须有 command、http 必须有合法 URL、enabled 默认 true；`mcp` 段缺省 = 空列表（特性关闭）。
- [x] `internal/mcp`：`Client` 封装官方 go-sdk——`Connect(ctx, serverCfg)`（stdio 用 `CommandTransport`、http 用 `StreamableClientTransport`，成功后 Initialize）、`ListTools`（拉工具定义，支持 `tools` 白名单过滤）、`Close()`；连接失败返回 error 交上层降级。
- [x] 失败隔离单元测试：连不存在的 command / 不可达 URL 返回明确 error；进程内起官方 go-sdk streamable HTTP server 的 httptest 集成——连接、ListTools 拿到工具定义。
- [x] stdio transport 集成测试：用 `go run` 或测试辅助二进制起一个真实子进程 MCP server，走 CommandTransport 全链路。
- [x] `go test ./internal/config ./internal/mcp`、`go vet` 通过；`internal/mcp` 覆盖率 ≥80%。

## Answer

实现并验证完成：

- **配置（`internal/config`）**：`MCPConfig{Servers []MCPServerConfig}` 挂在 `Config.MCP`（mapstructure `mcp`），字段 yaml key 与票面一致。校验 `validateMCP`：name 非空 + TrimSpace、重复 name 报 `duplicate`、transport 只认 `stdio|http`（小写归一）、stdio 必须有 command、http 必须有合法 http(s) URL（`url.Parse` 校验，与 embedding 同款）、`mcp` 段缺省 = 空列表。**`Enabled` 用 `*bool` + `IsEnabled()`**：viper 的 bool 零值分不清「缺省」与「显式 false」，而票面语义是「缺省 = 启用」（声明了 server 就是要用它），指针类型是唯一干净解法；`enabled: false` 显式停用。测试 9 例（解析全字段、缺省段、6 组校验矩阵、enabled 缺省/显式 false）。
- **客户端（`internal/mcp/client.go`）**：包不依赖 `internal/config`——连接所需字段重声明为 `ServerConfig`（含 `Env`，stdio 子进程环境；运行中扩出来的，见下）。`NewClient`：stdio → `mcp.CommandTransport{Command: exec.Cmd}`（`cmd.Env = cfg.Env`），http → `mcp.StreamableClientTransport{Endpoint: URL}`；`mcp.NewClient(...).Connect(ctx, transport, nil)` 一步完成连接 + Initialize（go-sdk 语义）。`ListTools(ctx, whitelist)` 拉全量后按白名单过滤（空 = 全部），返回 `[]ToolDefinition{Name, Description}`；`Session()` 暴露底层 session 供 02 票桥接 CallTool；`Close()` 关 session（stdio 场景 go-sdk 会终止子进程）。
- **测试（`internal/mcp/client_test.go`，4 例）**：http 集成——进程内 `mcp.NewStreamableHTTPHandler` + `httptest` 起官方 go-sdk server（两个工具 add/secret），断言连接、ListTools 全量 2 个、白名单过滤剩 1 个；失败隔离——不可达 URL（127.0.0.1:1）、不存在的 command、未支持 transport、空 name 四组返回明确 error；**stdio 全链路**——测试二进制 re-exec 模式（`-test.run=TestHelperMCPServer` + `BE_MCP_HELPER=1` env），真实子进程走 CommandTransport，断言 ListTools 与 CallTool（echo 回显）往返。
- **实现中的两个坑**：(1) go-sdk 的 stdio transport 读子进程 **stdout**，而 `go test` 二进制本身会向 stdout 写框架输出（`PASS` 等）——helper 里绝不能调 `t.Skip`/`t.Fatal`（它们的输出污染 JSON-RPC 流），只可用普通 `return` 分流；(2) 初版测试通过 `exec.Cmd` 传 `Env` 但 `NewClient` 内部自建 `cmd` 丢掉了 env，导致子进程当成普通测试跑、stdout 全是 `PASS` → `invalid character 'P'`——修法是 `ServerConfig` 增加 `Env` 字段（顺带成为真实能力：MCP server 常需要 env 注入，后续 config 也应透出）。
- 验证：`go test ./internal/config ./internal/mcp` 85 passed、`go vet ./...` 干净、gofmt 无差异、`internal/mcp` 覆盖率 83.8%（≥80%）。

## Comments
