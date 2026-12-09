# MCP 客户端走官方 go-sdk，工具名 `<server>_<tool>` 前缀化

P5 的 MCP 接入（`internal/mcp`）只做客户端：配置声明外部 MCP 服务器（`mcp.servers[]`），启动时逐个建立会话（stdio 子进程 / streamable HTTP），工具清单经 eino-ext `officialmcp` 桥接层转成 Eino `tool.InvokableTool`，套与内置工具同一套 `observed` 包装后进入**子 Agent** 工具集（与 `knowledge_search` 同层，主 Agent 不持有）。

## Considered Options

- **mark3labs/mcp-go 旧生态**：社区用得最多，但官方 `github.com/modelcontextprotocol/go-sdk` v1.x 已稳定且 stdio / streamable HTTP 开箱即用；eino-ext 的 `officialmcp.GetTools` 也基于官方 SDK。两层都用官方实现，避免绑进社区 fork 的协议追赶。
- **自己写桥接层**：`officialmcp.GetTools` 已完成「session → InvokableTool」的转换（含参数 schema 透传），自写是纯重复；本项目只在其外包一层 `mcpTool` 做前缀命名、来源描述与错误信封。
- **运行时工具名去重/映射表**：MCP 工具跨 server 必然重名（人人都有 search），映射表是配置旋钮，重名治理却永远只有一种正确答案——命名空间。`<server>_<tool>` 前缀是确定性解法，原工具名保留在描述头（`[MCP:<server> 原工具名 <orig>]`）供模型理解。
- **MCP 工具错误抛成 Agent run error**：外部工具故障是常态，error 中断整回合违背 P2/P3 以来的「外部故障不影响对话」原则。裁决为错误信封（`tool.EncodeError`，与内置工具一致）：调用失败以对模型可读的文本结果返回，回合继续。远端返回的文本属不可信外部输入，进信封前过 `tool.Redact`。
- **把本服务也暴露为 MCP server**：无真实消费方（单用户本地学习项目），反向能力是纯 YAGNI。

## Consequences

- **失败隔离三层**：单 server 连接失败 / 桥接失败只 Warn 降级（其余 server 与主服务照常，状态端点可见 `connected=false`）；全部失败时管理器为 nil、状态端点不挂载（真 nil 接口，防 typed-nil 挂路由 panic）；工具调用失败走错误信封不中断回合。
- **无热插拔**：会话随服务启动建立、随进程退出关闭；server 列表变化重连 = 重启服务。stdio 子进程挂掉不自动重启——学习项目下重启成本低于看护逻辑，状态端点让故障可见。
- **白名单与开关**：`tools` 白名单在拉取清单后过滤（原工具名维度）；`enabled: false` 在连接前跳过。缺省都是「全量」。
- **只桥接 tools**：MCP 的 resources / prompts / sampling 能力不接，本期只有工具调用一条链路。
