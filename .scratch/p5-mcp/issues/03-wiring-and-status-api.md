# 03: 装配、降级与 /api/mcp/servers 端点

**Spec:** [P5 MCP](../spec.md)

**What to build:** main.go 装配 MCP 工具进子 Agent 工具集、失败降级日志、状态查询端点。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `cmd/server/main.go`：启动时按配置逐个 Connect + BridgeTools——任一 server 失败记 Warn（含 server 名与原因）继续下一个；成功 server 的工具 append 进 `subAgentTools`（主 Agent 工具集不含 MCP 工具，与 knowledge_search 同层）；无 servers 配置时整段跳过（零开销）；进程退出时 Close 所有 session。
- [ ] `internal/httpx`：`GET /api/mcp/servers` 返回 `{servers: [{name, transport, connected, tools[]}]}`；`Deps.MCP` 为 nil 时不挂载（404），照 RAG 端点的窄接口模式（`mcpStatuser` 接口）。
- [ ] 降级集成测试：配置里混一个连不上的 server 与一个可达 server——启动成功、可达 server 工具可用、状态端点如实反映 connected=false。
- [ ] `go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
