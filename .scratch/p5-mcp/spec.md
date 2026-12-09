# P5 MCP：外部工具生态接入

Status: ready-for-agent

## Problem Statement

P1 以来 Agent 的能力边界一直由仓库内置工具决定（project_scan/search/read、terminal_exec、http_request、knowledge_search）。真实世界的 Agent 生态里大量能力已经以 MCP（Model Context Protocol）server 的形式存在——数据库查询、浏览器操作、SaaS API——自研每个工具既重复又是学习盲区。原项目清单里 MCP 客户端正是为此准备：让本仓库的 Agent 能把任意 MCP server 暴露的工具直接挂进自己的工具集，像内置工具一样被调用、被观测、被审批。

要解决三件具体的事：

1. **连接**：从配置声明的 MCP server 列表建立客户端连接（stdio 子进程与 streamable HTTP 两种 transport），拉取其工具清单。
2. **桥接**：把 MCP 工具转成 Eino `tool.InvokableTool`，与内置工具同构地进入子 Agent 工具集——复用 `observed` 包装，tool_call/tool_result 事件、耗时、脱敏全链路一致。
3. **隔离**：MCP server 不可用是外部依赖故障，不能拖垮主服务——连接失败降级 + 日志，Agent 继续用内置工具；工具名冲突不静默覆盖。

## Solution

新增 `internal/mcp` 深模块：

- **客户端管理**：按配置段逐个 server 连接（官方 `github.com/modelcontextprotocol/go-sdk` 的 client session；transport 用 `CommandTransport`（stdio）与 `StreamableClientTransport`（HTTP））；拉取工具清单经 `eino-ext/components/tool/mcp/officialmcp.GetTools`（学习点：官方 SDK 桥接层）。
- **工具桥接**：`GetTools` 返回的 `tool.BaseTool` 断言为 `tool.InvokableTool` 后套 `observed` 包装（与 knowledge_search 同一模式）；工具名按 `<server>_<tool>` 前缀化，杜绝跨 server/内置冲突，映射关系在工具描述里对模型说明。
- **配置**：`mcp.servers[]`（`name`、`transport: stdio|http`、stdio 的 `command/args/env`、http 的 `url`、可选 `tools` 白名单、可选 `enabled`）；无 servers 配置 = 特性整体关闭，启动零开销。
- **状态端点**：`GET /api/mcp/servers` 返回每个 server 的连接状态与已桥接工具名列表，供运维核对。

## User Stories

1. 作为代码学习者，我希望在 config.yaml 里声明一个 MCP server，重启后 Agent 就能调用它的工具，以便不写一行 Go 代码就扩展 Agent 能力。
2. 作为代码学习者，我希望 MCP 工具调用像内置工具一样出现在 SSE 的 tool_call/tool_result 事件里，以便前端与回放无差别展示。
3. 作为代码学习者，我希望 MCP server 进程崩溃或连不上时服务照常启动、其余工具照常可用，以便外部故障不传染。
4. 作为代码学习者，我希望看到每个 server 连接了哪些工具、用了什么前缀，以便排查「模型为什么没调用那个工具」。

## Decisions

- **D1 客户端用官方 go-sdk**：`github.com/modelcontextprotocol/go-sdk`（v1.x）是 MCP 官方 Go SDK，stdio 与 streamable HTTP 都开箱即用；eino-ext 的 `officialmcp` 桥接层也基于它——两层都用官方实现，不引 mark3labs/mcp-go 旧生态。
- **D2 进程内生命周期 + 启动连接**：client session 随服务启动建立、随进程退出关闭；不做运行时热插拔（重连=重启，YAGNI）。stdio 子进程挂掉不自动重启，状态端点可见。
- **D3 工具名 `<server>_<tool>` 前缀化**：MCP 工具名跨 server 必然冲突（人人都有 search）；前缀是确定性解法，不加映射配置旋钮。原工具名保留在描述里。
- **D4 失败隔离 = 降级不阻塞**：任一 server 连接失败只记 Warn，其余 server 与主服务照常；MCP 工具调用失败以 tool_result 的 error 信封返回给模型（与内置工具一致），不 error 出 Agent run——复用 P2/P3 的「外部故障不影响对话」原则。
- **D5 不做 MCP server 角色**：本期只做客户端（消费外部工具）；把本服务自己暴露成 MCP server 属反向能力，无真实需求。
- **D6 审批沿用现有机制**：MCP 工具与内置工具走同一 approval 中间件；不引入 per-server 审批策略（YAGNI）。

## Acceptance

- [ ] `mcp` 配置段：`servers[]`（name/transport/command/args/url/tools/enabled），校验非法 transport 与重复 name 启动失败；无 servers 时特性关闭、零开销。
- [ ] 连接：stdio（command+args）与 streamable HTTP（url）两种 transport 均可连上官方 go-sdk 的 server 并拉到工具清单；连接失败 Warn 降级不阻塞启动。
- [ ] 桥接：MCP 工具以 `<server>_<tool>` 名进入子 Agent 工具集，可被模型调用并返回结果；跨 server 同名工具不冲突；`observed` 事件链完整（tool_call/tool_result/duration_ms）。
- [ ] `GET /api/mcp/servers`：`{name, transport, connected, tools[]}` 列表；RAG 式 nil 依赖不挂载（404）。
- [ ] 集成测试：进程内起官方 go-sdk MCP server（streamable HTTP），断言拉取、调用、前缀、失败隔离；stdio 用真实子进程测一条。
- [ ] `go test ./...`、`go vet` 通过；`internal/mcp` 覆盖率 ≥80%。
- [ ] e2e（真实 Key）：config 声明一个进程内可见的 MCP server → Agent 实际调用其工具并引用结果 → `/api/mcp/servers` 状态一致。
- [ ] README「P1 不包含」移除 MCP；GLOSSARY 补 MCP 相关词条；ADR-0005 记录 D1-D4。

## Out of Scope

- MCP server 角色（把本服务暴露为 MCP server）（D5）
- 运行时热插拔/自动重连（D2）
- per-server 审批策略与权限分级（D6）
- MCP resources/prompts 能力（只桥接 tools）
- mark3labs/mcp-go 旧生态适配（D1）
- sampling 与 roots 扩展
