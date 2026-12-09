# 03: 装配、降级与 /api/mcp/servers 端点

**Spec:** [P5 MCP](../spec.md)

**What to build:** main.go 装配 MCP 工具进子 Agent 工具集、失败降级日志、状态查询端点。

**Blocked by:** 02

**Status:** resolved

- [x] `cmd/server/main.go`：启动时按配置逐个 Connect + BridgeTools——任一 server 失败记 Warn（含 server 名与原因）继续下一个；成功 server 的工具 append 进 `subAgentTools`（主 Agent 工具集不含 MCP 工具，与 knowledge_search 同层）；无 servers 配置时整段跳过（零开销）；进程退出时 Close 所有 session。
- [x] `internal/httpx`：`GET /api/mcp/servers` 返回 `{servers: [{name, transport, connected, tools[]}]}`；`Deps.MCP` 为 nil 时不挂载（404），照 RAG 端点的窄接口模式（`mcpStatuser` 接口）。
- [x] 降级集成测试：配置里混一个连不上的 server 与一个可达 server——启动成功、可达 server 工具可用、状态端点如实反映 connected=false。
- [x] `go test ./...`、`go vet` 通过。

## Answer

实现并验证完成：

- **Manager（`internal/mcp/manager.go`）**：评审驱动的设计——Manager **不做连接**（初版会重复 Connect，stdio 场景起两个子进程），只持有 main 装配时连接好的 client 并记录状态：`NewManager(configs, clients map[string]*Client, bridged map[string][]string)`，连接失败（client 为 nil）的 server 记 `connected=false`、`tools=[]`；`Status()` 返回副本；`Close()` 汇总关闭所有 session（stdio 子进程随之终止）。main 的 defer 保证进程退出时清理。
- **装配（`cmd/server/main.go`）**：`cfg.MCP.Servers` 为空整段跳过（零开销）；`IsEnabled()==false` 的 server 记 Info 跳过；逐个 `mcp.NewClient` 连接（失败记 Warn 含 server 名与原因，继续下一个——spec D4）→ `mcp.BridgeTools`（失败同样 Warn 降级）→ 前缀工具名收集进 bridged、工具 append 进 `subAgentTools`（两个子 Agent 共用；主 Agent 工具集不含 MCP 工具，与 knowledge_search 同层）；成功记 Info（含工具数）。`httpx.Deps.MCP = mcpManager`。
- **端点（`internal/httpx/mcp.go` + `dto/mcp.go`）**：`GET /api/mcp/servers` 返回 `{servers: [{name, transport, connected, tools[]}]}`；`mcpStatuser` 窄接口（`Status() []mcp.ServerState`，照 ragIndexer 模式直接用外部包类型，不造镜像结构）；`Deps.MCP` 为 nil 时不注册路由（404）。
- **测试**：`internal/mcp/manager_test.go` 2 例——混合降级（一个可达 http server + 一个不可达：connected=true/false 如实、live 带两个前缀工具、dead 无工具、Close 干净）与空配置（零 server 空状态）；`internal/httpx/mcp_integration_test.go` 2 例——状态端点信封字段逐项断言（含 dead server 的 stdio transport 透传）与 nil deps 不挂载。
- 验证：`go test ./...` 626 passed / 12 packages、`go vet` 干净、gofmt 无差异。

## Comments
