# Eino Agent

代码学习与项目分析场景的 AI Agent 后端。本文档定义项目内统一使用的领域语言；实现细节见代码与 `docs/adr/`。

## Language

### Agents

**Agent（智能体）**:
由模型驱动、可调用**工具**并产出**事件**的执行单元。本项目分**主 Agent**与**子 Agent**。
_Avoid_: Bot, assistant

**主 Agent（Main Agent）**:
对一次**会话**的输入负最终责任的 **Agent**；决定直接回答，还是调用**工具**或**子 Agent**。
_Avoid_: Orchestrator, router

**子 Agent（Sub-agent）**:
通过 **AgentTool** 暴露给**主 Agent** 的独立 **Agent**，专注一类任务，例如仓库分析、项目问答或数据库报表。
_Avoid_: Worker, helper agent

**AgentTool**:
把**子 Agent** 包装成**工具**供父 **Agent** 调用的适配器。
_Avoid_: Sub-agent tool, agent wrapper

**数据库报表（DB Report）**:
由 `db_report` **子 Agent** 把自然语言数据问题翻译成只读 SQL、查询服务自身 SQLite 并以 Markdown 表格呈现的任务；`db_schema`/`db_query` 只挂在该子 Agent 上。
_Avoid_: SQL agent, report bot

**Tool（工具）**:
模型可调用的确定性能力，例如扫描仓库、读取文件、执行终端命令。
_Avoid_: Function, action

### Conversation

**Session（会话）**:
一段持续的对话上下文，保存消息历史与所属项目信息。
_Avoid_: Conversation, chat

**Profile（画像）**:
会话所属用户的背景信息（类型、水平、目标等），用于组装提示词。
_Avoid_: User, persona

**Turn（回合）**:
从一次用户输入到最终回答的完整过程，其间可包含多次**工具**调用。
_Avoid_: Request, step

**Turn ID（回合标识）**:
标识一次**回合**的稳定 ID；**中断**与**恢复**前后保持不变，因此一次回合可以跨越多个请求。
_Avoid_: Request ID, trace ID

**SSE Event（事件）**:
**Agent** 运行时产生、经 SSE 推送给客户端的结构化消息，例如工具调用、文本增量、中断。
_Avoid_: Chunk, message

### Identity & Access

**认证（Authentication）**:
请求方用 **Bearer 令牌**证明身份的过程；服务校验 HS256 签名、`exp` 与 `sub`，再查一次**吊销**，不签发、不刷新令牌。
_Avoid_: Login, sign-in

**令牌（JWT）**:
外部 IdP 或 `scripts/jwt.sh` 用共享密钥签发的 HS256 凭证，`sub` 即**用户 ID**；必须带 `exp`，其他算法（含 `none`）一律拒绝。
_Avoid_: Session token, API key

**用户分域（User Scoping）**:
以**用户 ID** 为边界隔离会话、限流、配额与遥测的规则：读他人的会话返回 403，限流与配额按用户独立计算，成本与 trace 只对归属者可见。未启用**认证**时所有请求归属 `demo-user`，且不建**用户桶**。
_Avoid_: Tenant, namespace

**吊销（Revocation）**:
在令牌 `exp` 之前就让它失效的本地动作：`cmd/tokenctl` 写入 `revoked_tokens`（令牌哈希黑名单）或 `user_revocations`（按用户 + `iat` cutoff）；服务在验签之后、写身份之前查一次，命中即 401，查询失败返回 `code=500` 而不是放行。
_Avoid_: Blacklist, ban, logout

### Safety & Control

**Workspace（工作区）**:
**工具**允许访问的文件系统根目录边界；所有路径必须落在其内。
_Avoid_: Sandbox, root

**Interrupt（中断）**:
**Agent** 在需要外部决策时暂停执行并产出中断**事件**。
_Avoid_: Pause, suspension

**Approval（审批）**:
用户对破坏性操作的批准或拒绝决定，记录在案并驱动**恢复**。
_Avoid_: Permission, confirmation

**Checkpoint（检查点）**:
**中断**时持久化的 **Agent** 运行状态，用于之后**恢复**执行。
_Avoid_: Snapshot, savepoint

**Resume（恢复）**:
基于**检查点**从中断点继续执行**Agent**。
_Avoid_: Continue, retry

**ForceAnswer（强制回答）**:
当**工具**调用轮次达到迭代上限减一时，下一轮不再向模型暴露**工具**、强制其基于已有信息产出最终回答的机制。
_Avoid_: Fallback, cutoff

**限流（Rate Limit）**:
用令牌桶限制**瞬时请求速率**的两层机制：**IP 桶**在**认证**之前按 TCP 对端地址计桶（未认证流量的兜底），**用户桶**在认证之后按 `sub` 计桶；两层独立，一个已认证请求各消耗一个令牌，任一层超限都返回 HTTP 200 + `code=429` + `Retry-After`，区分靠 `rate_limit_rejected_total{scope}`。与**配额**的区别：限流管瞬时速率，配额管累计预算。
_Avoid_: Throttle, rate limiter config

**用户桶（User Bucket）**:
按**用户 ID** 计数的令牌桶，容量由 `rate_limit.user_rps` / `user_burst` 决定（`0` 表示继承 IP 层的 `rps` / `burst`）；请求没有身份（公开路由、预检、**认证**关闭）时不建桶。
_Avoid_: Per-user quota, session bucket

**Return Directly（直达返回）**:
**子 Agent** 的结果不再交回父 **Agent** 改写、直接作为最终回答返回给用户的模式。
_Avoid_: Early return, short-circuit

### Retrieval

**Retrieval（检索）**:
按自然语言查询从已索引的仓库**分块**里召回相关内容的能力；本项目用 BM25 与向量两路召回、RRF 融合，以 `knowledge_search` 工具暴露给**子 Agent**。
_Avoid_: Search（当指语义召回时）, query

**Chunk（分块）**:
索引前把仓库文件按行窗口（带重叠）切成的检索单元，带真实路径与起止行号；**检索**返回的最小单位。
_Avoid_: Segment, slice

**Embedding（向量化）**:
把**分块**文本映射成定长向量的过程，语义相近的文本向量距离更近；由可插拔的 OpenAI 兼容供应商完成，未配置时**检索**降级为纯 BM25。
_Avoid_: Vectorization, feature

**RRF（倒数排名融合）**:
混合**检索**的合并算法：每路召回的贡献取倒数排名之和（1/(k+rank)），只看名次不看原始分，BM25 与向量两路因此可比。
_Avoid_: Fusion, rerank

### External Tools

**MCP（Model Context Protocol）**:
连接外部工具服务器的开放协议；本项目只做客户端——把 **MCP 服务器**暴露的**工具**桥接进**子 Agent** 工具集。
_Avoid_: Plugin system, integration

**MCP 服务器（MCP Server）**:
按 MCP 协议提供**工具**清单与执行的外部进程或 HTTP 服务；在 `mcp.servers` 配置段声明，连不上时降级不阻塞启动。
_Avoid_: MCP backend, tool provider

**Transport（传输通道）**:
与 **MCP 服务器**通信的方式：`stdio`（子进程标准输入输出）或 `http`（streamable HTTP）。
_Avoid_: Connection, channel

**前缀名（Prefixed Tool Name）**:
桥接后的 **MCP** 工具在**工具**集里的名字：`<server>_<原工具名>`，杜绝跨服务器与内置重名。
_Avoid_: Namespaced name, qualified name

**Skill（技能）**:
工作区 `skills/<名称>/SKILL.md` 声明的程序性知识（某类任务的步骤与方法论）；清单进**子 Agent** 提示词，正文经 `read_skill` 按需读取。
_Avoid_: Prompt template, playbooks

### Observability & Cost

**Telemetry（遥测）**:
**Agent** 运行过程中产生、用于观测与计费的记录，包括**追踪**、指标与**成本**。
_Avoid_: Monitoring, logging

**Trace（追踪）**:
一次请求引发的完整执行链路，由一组有父子关系的 **Span** 组成。
_Avoid_: Call chain, request log

**Span（跨度）**:
**追踪**中一段有起止时间和结果的执行片段，例如一次**回合**、一次 **Agent** 运行、一次模型调用或**工具**调用。
_Avoid_: Step, stage

**Trace ID（追踪标识）**:
一次**追踪**的唯一标识，由发起该请求的请求 ID 决定：32 位十六进制的请求 ID（典型是 UUID 去横线）原样同值，其他形式取请求 ID 的 SHA-256 前 16 字节派生。
_Avoid_: Request ID（当指追踪标识时）, Correlation ID

**Model Call Record（模型调用记录）**:
一次实际模型调用的元数据：所用模型、所属 **Agent**、token 用量、耗时与结果状态。
_Avoid_: LLM log, inference log

**Price Table（价格表）**:
按模型声明的 token 单价，用于把 token 用量折算成**成本**。
_Avoid_: Rate card, pricing config

**Cost（成本）**:
一次模型调用的 token 用量按**价格表**折算出的金额。
_Avoid_: Price, expense

**Unpriced（未定价）**:
**价格表**中没有对应模型时，用量被记录、**成本**未知的状态。
_Avoid_: Free, unknown

**Retention（留存清理）**:
按 `retention_days` 删除过期**模型调用记录**与 **Span** 的后台任务；`0` 表示永久保留。
_Avoid_: Cleanup, purge job

**Quota（配额）**:
按时间窗累计的 token 与金额预算，在**回合**启动时检查；超限拒绝新**回合**，进行中的回合完成。与**限流**的区别：配额是预算累计，限流是瞬时速率。
_Avoid_: Budget cap, spending limit, throttle

### Reliability

**模型重试（Model Retry）**:
模型调用失败后按错误分类自动重发同一请求：429、5xx 与网络错误可重试，其余 4xx、`context.Canceled`、以及已取消或已过期（DeadlineExceeded）的 `ctx` 不重试；次数由 `deepseek.max_retries` 控制，退避用 ADK 默认指数 + 抖动。
_Avoid_: Retry policy, backoff config

**故障转移（Model Failover）**:
**模型重试**耗尽后切换到 `deepseek.fallback_model` 指定的备用模型再试一次；备用模型默认复用主 `base_url`/`api_key`，可由 `fallback_base_url`/`fallback_api_key` 覆盖。
_Avoid_: Fallback model（当指整个机制时）, model switchover

### Deployment

**容器镜像（Container Image）**:
`docker build` 产出的运行单元，名为 `eino-agent/server:<tag>`：多阶段构建、`CGO_ENABLED=0` 静态二进制、alpine 运行层（带 `/bin/sh`、`ca-certificates`、时区数据）、非 root 用户 `eino-agent`（uid 10001），内置两个二进制 `eino-agent-server` 与 `eino-agent-tokenctl`。
_Avoid_: Docker image, container artifact

**Compose 项目（Compose Project）**:
`docker-compose.yml` 定义的编排单元，项目名固定为 `eino-agent`，单服务 `server`，资源名统一带 `eino-agent` 前缀（网络 `eino-agent-net`、数据卷 `eino-agent-data`）；命名规则的出处是 `docs/adr/0012-containerization-and-ci.md`。
_Avoid_: Stack, deployment, k8s manifest

### Frontend

**会话侧栏（Session Sidebar）**:
`web/` 左栏的会话列表：按 `updated_at` 倒序显示标题、相对时间与项目路径，支持分页「加载更多」、新建、切换与软删除；删除后若删的是当前会话则回到空态。
_Avoid_: Sidebar widget, chat list panel

**流式视图（Streaming View）**:
把 `/api/chat/stream` 的 SSE 帧渲染成回答的界面状态：`delta` 逐片拼接到当前 assistant 气泡，`progress`/`observe` 显示为最近一条状态行，`done` 落地消息并刷新会话元数据。
_Avoid_: Live view, socket view, streaming widget

**审批弹窗（Approval Dialog）**:
收到 `interrupt` 时弹出的对话框：展示 `tool_name`、JSON 参数与原因，批准或拒绝后带 `approval_id` 调 `/api/chat/resume` 续跑；同一个 `approval_id` 只能提交一次，失败后弹窗锁定。
_Avoid_: Confirm modal, permission prompt

**图表渲染（Diagram Rendering）**:
将已完成回答的 Mermaid 围栏源码经同步 rehype 标记、隔离异步布局转换为 SVG 图片的过程；流式视图只显示源码，完成后渲染，失败保留源码。安全与队列决策见 `docs/adr/0014-mermaid-rendering.md`。
_Avoid_: Inline SVG injection, live diagram editor

**配置热更新（Config Hot Reload）**:
不重启进程就让部分配置生效：`config.Watch` 用进程级 viper 实例监听 `config.yaml`，SIGHUP 复用同一重载路径；限流/配额/价格表经 `atomic.Pointer` 原子替换，日志级别经 `slog.LevelVar` 调整。环境变量在重载时仍优先于文件，被 env 钉住的字段改文件无效并输出 Warn。决策见 `docs/adr/0015-config-hot-reload.md`。
_Avoid_: Live config push, restartless deploy
