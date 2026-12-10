# eino-agent（P1 核心闭环）

本地运行的代码学习 Agent 后端：Gin 提供 HTTP/SSE，Eino ADK 驱动主 Agent 与子 Agent，SQLite 持久化会话、消息、审批和检查点。P1 只交付后端，验收通过 curl 或 `scripts/e2e.sh` 完成。

## 架构

```
POST /api/chat[/stream]
        │
        ▼
conversation.Service ──► compose（主 Agent）
        │                    ├── repo_analyzer（只读分析，八节报告）
        │                    ├── project_qa（基于证据的追问）
        │                    └── db_report（只读数据库报表）
        │
        ├── project_scan / project_search / read_files   （工作区只读）
        ├── terminal_exec                                （命令边界 + OS 沙箱 + 危险命令审批）
        └── http_request                                 （SSRF 防护 + 域名白名单）
```

- 主 Agent 通过 AgentTool 调用 `repo_analyzer`、`project_qa` 和 `db_report`；workspace 子 Agent 只拿到只读工作区工具，`db_report` 只拿到 `db_schema`/`db_query`。
- `terminal_exec` 识别到破坏性命令时触发 Eino 中断，审批通过后恢复执行；拒绝则不执行。
- 每次流式运行都有 checkpoint；`/api/chat/resume` 用审批决定恢复。
- 配置分两层：`config.yaml` 放结构化配置，`.env` 放密钥和机器差异项。

## 前置条件

- Go 1.26+（与 `go.mod` 一致）
- Node 22.22+ 与 npm（只有前端需要；`web/` 用 `npm ci` 安装）
- DeepSeek API Key（或兼容 OpenAI Chat Completions 的网关）
- 运行脚本需要 `curl` 和 `python3`
- 二进制/`go run` 不需要 Docker；也可以只用 Docker（见「用 Docker Compose 启动」，那时本机不需要 Go）
- macOS/Linux

## 快速开始

```bash
cp .env.example .env
# 编辑 .env，填入 DEEPSEEK_API_KEY
go run ./cmd/server
```

启动后可检查：

```bash
curl -s http://127.0.0.1:8088/healthz
# {"status":"ok"}

curl -s http://127.0.0.1:8088/api/version
```

默认监听 `127.0.0.1:8088`。服务会自动读取当前目录的 `.env`；`.env` 已被 `.gitignore` 忽略，不要提交。

`deepseek-flash` 在当前账号不可用时，改 `.env` 里的 `DEEPSEEK_MODEL` 即可。

### 用前端界面

`web/` 是一个 Vite + React + TypeScript 的单页应用，只跑在开发服务器上，用 Vite 代理把 `/api`、`/healthz`、`/metrics` 转到 `127.0.0.1:8088`（同源，不需要开 CORS）。界面里能做：会话列表与分页、新建/切换/删除会话、看历史消息回放、流式对话（阶段提示、Markdown 表格与代码高亮）、危险命令的审批弹窗、Bearer 令牌。取舍见 `docs/adr/0013-react-frontend-mvp.md`。

```bash
# 一个终端跑服务（先确认 8088 没被占用）
go run ./cmd/server

# 另一个终端跑前端
cd web && npm ci && npm run dev      # http://localhost:5173
```

`npm ci` 需要 Node 22.22+（`jsdom@31` 的下限）。前端只访问开发代理，因此没有生产构建部署、没有 SSR、也没有从 Go 服务托管静态产物。

界面能力与边界：

- 会话侧栏按 `updated_at` 倒序显示标题、相对时间与项目路径，`has_more` 时出现「加载更多」；删除是软删（后端标记删除，列表里移除）。
- 历史消息从最早一条开始翻页加载（接口是 `created_at ASC`，每页 200、最多 5 页）：**超过 1000 条时只显示最早的 1000 条，更新的消息不会加载**，时间线顶部会给出提示；assistant 消息的 `render_events` 只回放 `progress`/`observe`/`tool_*`/`interrupt`，跳过 `ready`/`session`/`done`。
- 发送走 `POST /api/chat/stream`，`delta` 逐片拼接、`progress`/`observe` 显示为状态行，`done` 落地消息并刷新会话标题；同一会话进行中再次提交会被禁言（后端对这个会话是串行锁，前端不排队）。
- 收到 `interrupt` 弹出审批框（工具名、JSON 参数、原因、备注），批准/拒绝都调 `/api/chat/resume` 并在同一条流里继续；同一个 `approval_id` 只能提交一次，失败后对话框锁死只留「关闭」。
- 401 弹令牌输入框（存 `localStorage`，标题栏可清除）；限流 429 读 `Retry-After` 显示冷却秒数并禁用发送；SSE `error` 与配额 `quota` 都带可读提示与可复制的 `trace_id`。

Mermaid 围栏由 rehype 在高亮前捕获，懒加载 mermaid 12.4.1，在无同源权限的 sandbox iframe 中布局，再以 Blob SVG 图片展示（不把 SVG 插入应用 DOM，不开放图内点击）。跟随系统深浅主题，失败显示中文提示和源码；图内配置指令/frontmatter 不接受，源码上限 20000 字符、Mermaid 支持图型的 maxEdges=200（不是跨图型统一上限，201 条时序消息仍可能渲染），超时 15 秒回退（无法抢占同步布局 CPU）。宽图可横向滚动。取舍见 `docs/adr/0014-mermaid-rendering.md`；Node 门槛不变。隔离渲染使用约 5.43 MB（未压缩）的独立经典脚本 bundle，仅需要图表时按需加载；这是避免扩张开发服务器 CORS 权限的体积代价。

### 用 Docker Compose 启动

镜像自带 Go 运行时之外的全部依赖（`/bin/sh`、`ca-certificates`、时区数据），所以本机只需要 Docker（镜像结构、命名与 CI 的取舍见 `docs/adr/0012-containerization-and-ci.md`）：

```bash
cp .env.example .env          # 填 DEEPSEEK_API_KEY

docker compose up -d          # 首次会构建 eino-agent/server:local
curl -s 127.0.0.1:8088/healthz   # {"status":"ok"}
docker compose ps             # STATUS 应包含 (healthy)
```

容器内的布局与宿主不同，靠 Compose 的 env 覆盖达成（`config.yaml` 本身不改）：

| 项 | 值 | 说明 |
| --- | --- | --- |
| `SERVER_ADDR` | `0.0.0.0:8088` | 默认的 `127.0.0.1` 在容器里只能被自己访问 |
| `SQLITE_PATH` | `/data/agent.db` | 命名卷 `eino-agent-data`，**不再用宿主的 `./data`** |
| `WORKSPACE_ROOT` | `/workspace` | 宿主 `./workspace` 读写挂载（`skills/` 在这里） |
| `CONFIG_PATH` | `/app/config.yaml` | 宿主 `./config.yaml` 以只读方式挂到同一路径 |

改了 `config.yaml` 后 `docker compose restart server` 即可生效，不必重建镜像；改 `.env` 同样重启即可。宿主端口默认只绑 `127.0.0.1`，换端口用 `EINO_AGENT_PORT=9090 docker compose up -d`。

需要 **Docker Compose ≥ 2.24**：`env_file` 的 `path` / `required` 长语法从那个版本才有（旧版会直接报错）。本机 compose v5、GitHub `ubuntu-latest` 自带的 compose 都满足。

```bash
docker compose logs -f server              # 跟踪日志
docker compose exec server eino-agent-tokenctl list          # 容器内就是服务用的那个二进制
docker compose exec server eino-agent-tokenctl revoke-token "<token>"
docker compose down                        # 停容器与网络，数据卷保留
docker compose down -v                     # 连 eino-agent-data 一起删（SQLite 没了）
```

排查时常用 `docker compose config` 看展开后的配置，但**它会把 `.env` 里的真实 `DEEPSEEK_API_KEY` 原样打印出来**：不要把该输出贴进工单、聊天或 CI 日志；只做校验时用 `docker compose config --quiet`（CI 就是这么用的）。

## 命名规范

所有容器资源共用 `eino-agent` 前缀（与 module 名、telemetry `service_name` 一致，见 `docs/adr/0012-containerization-and-ci.md`）：

| 资源 | 名字 |
| --- | --- |
| Compose 项目 | `eino-agent` |
| 镜像 | `eino-agent/server:<tag>`（本地默认 `:local`，CI 用 `:ci`） |
| 服务 | `server` |
| 容器 | `eino-agent-server` |
| 网络 | `eino-agent-net` |
| 数据卷 | `eino-agent-data` |
| 镜像内二进制 | `/usr/local/bin/eino-agent-server`、`/usr/local/bin/eino-agent-tokenctl` |
| Compose 插值变量 | `EINO_AGENT_IMAGE`、`EINO_AGENT_PORT` |

**配置键与 `SERVER_`/`AUTH_`/`RATE_LIMIT_` 这类 env 前缀是「域前缀」，不随资源前缀变化**：容器化只改资源名，不改配置面。

## 配置

- `config.yaml`：端口、鉴权（`auth`）、限流、配额（`quota`）、CORS、SQLite、工作区、历史条数、Agent 迭代上限、工具限制、可观测性（`telemetry`）、价格表（`pricing`）、embedding（`embedding`）、MCP 服务器（`mcp`）、日志。
- `.env`：`DEEPSEEK_API_KEY` 必填；其余环境变量覆盖 YAML 的同名项。
- `telemetry` 与 `pricing` **只能**在 `config.yaml` 里配置，没有对应的环境变量。详见「可观测性与成本」。
- `CONFIG_PATH` 可指定其他 YAML 文件。

### 热更新支持

修改 `config.yaml` 文件后 viper 自动检测生效，或发 `kill -HUP <pid>` 立即触发；不需要重启。见 `docs/adr/0015-config-hot-reload.md`。

**环境变量仍然优先**：启动时用 env 覆盖过的字段（例如 `RATE_LIMIT_USER_RPS`）在重载时继续以 env 为准，改 `config.yaml` 不会生效；这种情况下服务日志会输出 `file values shadowed by environment variables` 并列出字段名，不会静默忽略。

| 字段 | 触发方式 |
| --- | --- |
| `rate_limit.rps` / `burst` / `user_rps` / `user_burst` | 文件变化 或 SIGHUP；存量桶令牌归零，与重启语义一致 |
| `quota.enabled` / `token_limit` / `cost_limit_micros` | 文件变化 或 SIGHUP |
| `pricing.models` / `currency` / `version` | 文件变化 或 SIGHUP |
| `logging.level` | 文件变化 或 SIGHUP；不替换 handler，不重建 goroutine |

以下字段**需要重启**（热更新会输出 Warn 并跳过）：

| 字段 | 原因 |
| --- | --- |
| `server.addr` | HTTP 服务器已绑定端口 |
| `sqlite.path` | 数据库文件句柄在启动时打开 |
| `auth.enabled` / `auth.jwt_secret` | JWT 中间件在 router 装配时固定 |
| `cors.allowed_origins` 等 | CORS 中间件在 router 装配时固定 |
| `workspace.root` | Workspace 在启动时校验并建立 |
| `quota.period` | 窗口语义（`none`/`daily`）中途切换会让"累计"含义漂移，保留启动值 |
| 其余字段（`agent.*`、`deepseek.model`、`retry`/`failover`、`telemetry.*`、`mcp.*`、`rag.*`） | 本轮未接入热更；改文件不会生效，需重启 |

热更不做完整校验：把 `rate_limit.rps`/`burst` 写成 0 或负数会被拒绝并保留当前值，其余字段的非法值可能让相关功能异常——改完配置先用 `go run ./cmd/server` 试一次再下发。



完整变量与默认值见 `.env.example`。常用项：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DEEPSEEK_API_KEY` | 空 | 必填 |
| `DEEPSEEK_BASE_URL` | `https://api.deepseek.com/v1` | OpenAI 兼容地址 |
| `DEEPSEEK_MODEL` | `deepseek-flash` | 模型名 |
| `SERVER_ADDR` | `127.0.0.1:8088` | 监听地址 |
| `AUTH_ENABLED` | `false` | 启用 JWT Bearer 鉴权；详见「鉴权与多用户」 |
| `AUTH_JWT_SECRET` | 空 | HS256 共享密钥；启用时必填且至少 32 字节 |
| `RATE_LIMIT_ENABLED` | `true` | 是否启用令牌桶限流（IP 层与用户层） |
| `RATE_LIMIT_RPS` | `20` | 每个客户端每秒补充的令牌数 |
| `RATE_LIMIT_BURST` | `40` | 每个客户端的突发容量 |
| `RATE_LIMIT_USER_RPS` | `0` | 每个用户的每秒补充令牌数；`0` 表示继承 `RATE_LIMIT_RPS` |
| `RATE_LIMIT_USER_BURST` | `0` | 每个用户的突发容量；`0` 表示继承 `RATE_LIMIT_BURST` |
| `QUOTA_ENABLED` | `false` | 是否启用配额（预算上限拦截）；详见「配额（预算上限）」 |
| `QUOTA_TOKEN_LIMIT` | `0` | 窗口内累计 token 上限；0 表示不设限 |
| `QUOTA_COST_LIMIT_MICROS` | `0` | 窗口内累计金额上限（微元）；0 表示不设限 |
| `QUOTA_PERIOD` | `none` | `none` 或 `daily` |
| `CORS_ALLOWED_ORIGINS` | 空 | 允许的浏览器源，逗号分隔；空表示不启用 CORS |
| `CORS_ALLOW_CREDENTIALS` | `false` | 是否允许跨域请求携带凭据 |
| `CORS_MAX_AGE` | `12h` | 预检结果缓存时长 |
| `EMBEDDING_API_KEY` | 空 | embedding 供应商的 Key；不配则 RAG 降级为纯 BM25（见「检索增强（RAG）」） |
| `EMBEDDING_BASE_URL` | `https://api.siliconflow.cn/v1` | OpenAI 兼容 embedding 地址 |
| `EMBEDDING_MODEL` | 空 | embedding 模型名（配了 Key 则必填，如 `BAAI/bge-m3`） |
| `HTTP_ALLOWED_HOSTS` | 空 | `http_request` 出站域名白名单，逗号分隔；空表示允许任意公网域名 |
| `SQLITE_PATH` | `./data/agent.db` | 数据库文件 |
| `WORKSPACE_ROOT` | `./workspace` | 工具可访问的根目录；不存在时服务启动会自动创建 |
| `HISTORY_MAX_MESSAGES` | `20` | 每轮带给模型的历史消息数 |
| `AGENT_MAX_ITERATIONS` | `30` | compose 的迭代上限 |
| `AGENT_REPO_ANALYZER_MAX_ITERATIONS` | `20` | repo_analyzer 的迭代上限 |
| `AGENT_PROJECT_QA_MAX_ITERATIONS` | `10` | project_qa 的迭代上限 |
| `AGENT_DB_REPORT_MAX_ITERATIONS` | `10` | db_report 的迭代上限 |
| `LOG_LEVEL` / `LOG_FORMAT` | `info` / `json` | 日志 |

工具限制只能在 `config.yaml` 的 `tools` 块里调整（`http_allowed_hosts` 也可用 `HTTP_ALLOWED_HOSTS` 环境变量，逗号分隔）。每个限额都有硬上限，配置只能调低、不能突破：

| YAML 键 | 默认值 | 硬上限 | 说明 |
| --- | --- | --- | --- |
| `scan_max_depth` | `8` | `32` | `project_scan` 最大深度 |
| `scan_max_entries` | `350` | `5000` | 扫描条目数 |
| `search_max_results` | `80` | `1000` | 搜索结果条数 |
| `search_max_line_chars` | `260` | `2000` | 命中行截断长度 |
| `search_max_file_bytes` | `524288` | `16777216` | 单文件搜索上限 |
| `read_max_files` | `10` | `20` | 一次读取文件数 |
| `read_max_chars` | `5000` | `50000` | 读取内容长度 |
| `terminal_timeout_seconds` | `10` | `60` | `terminal_exec` 超时 |
| `terminal_max_output_chars` | `8000` | `32000` | 终端输出截断长度 |
| `http_timeout_seconds` | `15` | `60` | `http_request` 超时 |
| `http_max_request_body_bytes` | `65536` | `1048576` | 请求体上限 |
| `http_max_response_bytes` | `1048576` | `8388608` | 响应体上限 |
| `http_max_redirects` | `10` | `30` | 跟随重定向次数 |
| `http_allowed_hosts` | 空 | — | 出站域名白名单；支持精确域名和 `*.example.com` 子域通配 |

Agent 迭代达到上限减一时，下一轮不再暴露工具并追加一条系统消息要求直接回答；硬上限为配置值加一。恢复运行会重新开始计数（见「已知限制」）。

## 检索增强（RAG）

工作区代码与 Markdown 被切成带真实路径与行号的 **chunk**，索引在进程内做混合检索（BM25 关键词 + 向量语义，RRF 融合，见 `docs/adr/0004`）。向量库不引入外部中间件：向量存 SQLite、启动时加载进内存、查询暴力余弦扫描（千级 chunk 足够）。

- **索引**：`POST /api/rag/index`（body 可选 `path`，默认工作区根）触发（重新）索引，按 chunk 内容哈希跳过未变文件，第二次调用应全部 `skipped`；`GET /api/rag/status` 查看索引状态。服务启动时若发现索引指向的工作区根与当前不符会记 Warn 提示重建。
- **检索**：两个子 Agent（`repo_analyzer`/`project_qa`）都带 `knowledge_search` 工具——自然语言问题优先用它拿语义相关证据（返回 `path`/`start_line`/`end_line`/`score`），精确符号定位仍用 `project_search`；`project_qa` 提示词已引导该优先级。
- **降级**：`EMBEDDING_API_KEY` 未配置时 RAG 降级为纯 BM25（启动 Info 日志显式说明，不是静默失败）；embedding 调用失败或向量维度不匹配（换过 embedding 模型）时检索同样退回 BM25 + Warn，问答能力不整体失效。DeepSeek 自身无 embedding API，需自备 OpenAI 兼容供应商（siliconflow/dashscope/OpenAI 等）。

## MCP 工具接入

在 `config.yaml` 里声明外部 MCP（Model Context Protocol）server，重启后其工具以 `<server>_<工具名>` 的前缀名进入两个子 Agent（`repo_analyzer`/`project_qa`）的工具集，像内置工具一样被调用、被审批、出现在 SSE 的 `tool_call`/`tool_result` 事件里（见 `docs/adr/0005`）。

```yaml
mcp:
  servers:
    - name: calc                      # 必填且不可重复；也是工具名前缀
      transport: stdio                # stdio | http
      command: "uvx"                  # stdio：子进程命令
      args: ["mcp-server-fetch"]      # stdio：命令参数
      env: ["KEY=value"]              # stdio：子进程环境变量（KEY=VALUE）；缺省继承父进程
      # url: "http://127.0.0.1:9100/mcp"  # http（streamable）：端点地址
      # tools: ["fetch"]              # 可选白名单；缺省桥接全部工具
      # enabled: false                # 可选开关；缺省 true
```

| YAML 键 | 必填 | 说明 |
| --- | --- | --- |
| `name` | 是 | 服务器名，配置内不可重复；工具以 `<name>_<原工具名>` 前缀化，杜绝跨 server 冲突 |
| `transport` | 是 | `stdio`（子进程）或 `http`（streamable HTTP） |
| `command` / `args` / `env` | stdio 必填 `command` | stdio 子进程的命令、参数与环境变量 |
| `url` | http 必填 | streamable HTTP 端点 |
| `tools` | 否 | 原工具名白名单；空表示全部 |
| `enabled` | 否 | 设为 `false` 跳过该服务器（不连接） |

- **连接**：客户端基于官方 `github.com/modelcontextprotocol/go-sdk`，会话随服务启动建立、随进程退出关闭；无 `mcp.servers` 配置时特性整体关闭（零开销，状态端点不挂载）。
- **桥接**：经 eino-ext `officialmcp` 拉取并转换工具清单；工具描述带 `[MCP:<server> 原工具名 <orig>]` 头，参数 schema 原样透传。
- **降级**：任一 server 连不上或桥接失败只记 Warn，服务照常启动、其余工具可用（`GET /api/mcp/servers` 可见 `connected=false`）；MCP 工具调用失败以错误信封返回给模型（与内置工具一致），不会中断 Agent 回合。stdio 子进程挂掉不自动重启（重连 = 重启服务）。

## Skills（技能注入）

在工作区放 `skills/<名称>/SKILL.md`（Claude Code 同款格式），重启后该技能进入两个子 Agent 的「可用技能」清单；模型需要某类任务的步骤与方法论时用 `read_skill` 工具读取正文并照做（见 `docs/adr/0006`）。

下面是 `workspace/skills/go-review/SKILL.md` 的示例（frontmatter 不支持行内注释——`name` 的值必须与目录名完全一致，否则该技能被跳过）：

```markdown
---
name: go-review
description: "评审 Go 代码的步骤与方法论"
---
（正文：给模型看的步骤，按需读取，不占启动上下文）
```

- **清单**：`GET /api/skills` 返回已加载技能（name/description）；启动扫描一次，改技能 = 重启服务。frontmatter 只认 `name`/`description` 两个扁平字段；name 与目录名不一致、缺字段或围栏不完整的文件跳过 + Warn，不阻塞启动。
- **读取**：`read_skill` 只接受清单里已注册的技能名（白名单语义，路径永不来自模型输入）；返回 SKILL.md 全文，超 `read_max_chars` 截断。
- **关闭**：零技能（无 `skills/` 目录或目录为空）时特性整体关闭——无工具、无提示词段、端点 404。

## 数据库报表（db_report）

`db_report` 子 Agent 把自然语言的数据问题翻译成 SQL，查询**本服务自己的 SQLite 数据库**并输出 Markdown 报表（见 `docs/adr/0007`）。它不连接 MySQL 等外部报表库——clone 下来就能跑，库里的会话、消息、模型调用、Span、RAG 分块就是现成的数据集。

```text
用户：统计 model_calls 里每个模型的调用次数和总 token
主 Agent → db_report → db_schema（看表结构）→ db_query（单条 SELECT）→ Markdown 表格 + 结论
```

- **只读双保险**：独立连接以 `mode=ro` + `PRAGMA query_only=ON` 打开；语句只允许单条 `SELECT`/`WITH`，写关键词与 `sqlite_*` 系统表被拒——模型写不进任何数据。
- **上限**：单次最多返回 200 行、单元格超 300 字符截断、查询超时 5 秒；`cost_micros` 按微单位换算成元展示。
- **隔离**：`db_schema`/`db_query` 只挂在 `db_report` 子 Agent；repo_analyzer/project_qa 不持有 SQL 能力。

## 模型重试与故障转移

模型调用层挂了 ADK 原生的重试与故障转移（见 `docs/adr/0008`），对上层透明：`/api/chat` 的请求格式与事件类型不变，被拒绝的尝试不会产出事件（流式下已推给客户端的残片除外，见下文「流式可见性」）。

**错误分类**（`internal/agent/retry.go` 的 `isRetryable`，重试与故障转移共用）：

| 错误 | 是否重试 | 理由 |
| --- | --- | --- |
| 429 限流、≥500 服务端错误 | 是 | 瞬时过载 |
| 其他 4xx（400/401/403…） | 否 | 参数或凭据错误，重试只烧配额 |
| 非 API 错误（拨号失败、连接重置、客户端超时） | 是 | 网络抖动 |
| `context.Canceled` 或 ctx 已取消/过期 | 否 | 用户主动断开 |

流式中途的错误来自 go-openai 的 `*APIError`，其 `HTTPStatusCode` 字段是 `json:"-"`，流内解析拿不到状态码（响应已经是 200），因此**不重试**——无法证明它是瞬时故障。非 JSON 错误体产生的 `*RequestError` 仍带状态码，按上表分类。

**配置**（`deepseek` 块 / `DEEPSEEK_*` 环境变量）：

| 键 | 默认值 | 说明 |
| --- | --- | --- |
| `max_retries` | `2` | 首次尝试之外的重试次数；`0` 关闭重试层 |
| `fallback_model` | 空 | 非空才启用故障转移；重试耗尽后切到该模型 |
| `fallback_base_url` | 空 | 空则复用主 `base_url` |
| `fallback_api_key` | 空 | 空则复用主 `api_key`；跨供应商时用它 |

- **退避**：ADK 默认指数退避 + 抖动（base 100ms、上限 10s）。
- **故障转移次数固定 1**：只配了一个备用模型，多轮切换无意义。
- **流式可见性**：ADK 在流式下先消费完整条流再决策，失败尝试的部分 `delta` 可能已经推给客户端；重试成功后客户端会看到「前一段残片 + 完整回答」。前端不做去重。
- **遥测**：每次尝试都算一次模型调用，所以一次重试会产生多条 `model_calls`——这是有意的，失败尝试也要可见。

## 终端隔离

`terminal_exec` 有三层约束：

1. **命令边界**：执行前做词法分析，只允许工作区（以及临时目录）内的路径读写；`cd` 不能离开工作区，重定向、管道、`&&`/`;`、symlink 都会按真实路径检查。拒绝命令替换、here-doc、子 shell、嵌套 shell，以及 `sudo`、`ssh`、`curl`、`launchctl`、`crontab` 等越界能力；解释器内联代码（`python -c`、`node -e` 等）也会被拒绝。
2. **危险命令审批**：`rm -rf`、`mkfs`、`dd`、`git push`、`find -delete`、递归 `chmod`/`chown`、`shred` 等命中后返回 409 并触发审批，审批通过才执行。
3. **OS 沙箱**：macOS 使用 `sandbox-exec`，只允许写工作区、临时目录和常见构建缓存，拒绝读取 SSH/AWS/GnuPG/钥匙串等敏感目录，并禁止网络；Linux 使用 `bwrap` 只读挂载系统目录、绑定工作区，用 tmpfs 隔离 `/tmp`，并隔离网络命名空间。两者都在运行时探测，不可用时回退到前两层（仅词法边界，不是完整隔离）。

临时目录（`TMPDIR`、`/tmp`）按设计可写；如果工作区本身位于临时目录下，其同级的其他临时路径也会被视为可写。

## HTTP 出站策略

`http_request` 在地址层面始终拒绝本机、私有、链路本地、多播和其他特殊用途地址，并固定 DNS 解析结果以防重绑定。另可在 `tools.http_allowed_hosts`（或 `HTTP_ALLOWED_HOSTS`）配置出站域名白名单：

- 精确域名：`api.github.com`；通配子域：`*.githubusercontent.com`（匹配子域，不匹配裸域）。
- 大小写不敏感，忽略末尾的点；条目不能包含协议、路径、端口或凭据。
- 初始请求和每一次重定向都会检查白名单；白名单为空时允许任意公网域名。
- 命中白名单后仍会做地址检查，因此 `localhost`、内网 IP 和解析到内网域名的请求依旧会被拒绝。

白名单是进程内的静态配置，修改后需要重启服务。

## HTTP API

除 `/healthz` 与 SSE 流外，业务响应使用统一信封；HTTP 状态码固定为 200，业务结果看 `code`：

```json
{"code":0,"message":"ok","data":{},"trace_id":"..."}
```

错误码：`0` 成功、`400` 请求非法、`401` 未认证、`403` 越权、`429` 限流或配额超限（二者靠响应体区分：限流时 `data` 为空并带 `Retry-After` 头，配额超限时 `data` 携带 `quota` 对象，见「配额（预算上限）」）、`500` 内部错误、`10000` 未知错误（保留，用于无法归类到上述错误码的失败）。

限流是**两层令牌桶**（见 `docs/adr/0010-per-user-rate-limit.md`）：先按客户端 IP（TCP 对端地址，不信任 `X-Forwarded-For`）计桶，认证通过后再按用户 ID 计一个独立的桶。顺序即语义——`CORS → IP 桶 → 认证 → 用户桶 → handler`：未认证流量（以及被 401 拦下的请求）只受 IP 层约束，能走到用户层的请求一定带身份。一个已认证请求同时消耗两个令牌（IP 桶一个、自己的用户桶一个），任一层超限都返回同一份 429 信封。

用户桶的容量用 `rate_limit.user_rps` / `user_burst` 配置，`0` 表示按字段继承 `rps` / `burst`（默认就是每用户与每 IP 同档）；`rate_limit.enabled=true` 时负值启动失败（YAML 与 `RATE_LIMIT_USER_*` 一致），关闭时整块惰性；`auth.enabled=false` 时这两项不生效，也不建用户桶。公开路由（`/healthz`、`/api/version`、`/metrics`）与 `OPTIONS` 预检不计用户桶，也不回落 `demo-user`——否则所有未认证调用方会挤进同一个桶。注意两层豁免不同：**IP 桶只豁免 `/healthz` 与 `OPTIONS` 预检**，`/api/version` 与 `/metrics` 仍会消耗 IP 桶的令牌，只是不计用户桶。

超限时 HTTP 仍为 200，响应 `code=429` + `message=rate limit exceeded` + `Retry-After` 头，`data` 为空；IP 层与用户层响应逐字一致，客户端只需一套退避逻辑，区分哪一层靠指标 `rate_limit_rejected_total{scope="ip"|"user"}`。CORS 默认关闭；只有 `cors.allowed_origins` 中的源会收到 CORS 响应头，预检请求返回 204。令牌桶是单实例内存态，重启归零；多副本共享桶需要外部存储（如 Redis），P1 未引入。限流管的是**瞬时速率**，配额管的是**累计预算**，两者独立生效（见「配额（预算上限）」）。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 存活检查 |
| GET | `/api/version` | 版本与 Go 版本 |
| POST | `/api/chat` | 非流式一轮对话 |
| POST | `/api/chat/stream` | SSE 流式一轮对话 |
| POST | `/api/chat/resume` | 审批后恢复运行 |
| GET | `/api/sessions` | 会话分页列表 |
| GET | `/api/sessions/:id` | 会话详情 |
| GET | `/api/sessions/:id/messages` | 消息分页（含 `render_events`；assistant 消息另带该回合的 `usage` 与 `cost`） |
| GET | `/api/sessions/:id/usage` | 会话的 token 用量与成本（按 turn / agent 拆分） |
| DELETE | `/api/sessions/:id` | 软删除会话 |
| GET | `/api/cost/summary` | 按 model/agent/session 聚合成本 |
| GET | `/api/quota` | 当前配额预算、窗口用量与剩余量（未启用时 `{"enabled":false}`） |
| POST | `/api/rag/index` | （重新）索引工作区（或其子路径），返回 `{files, chunks, skipped, duration_ms}` |
| GET | `/api/rag/status` | 索引状态 `{indexed_files, chunks, has_embedding, model, dimensions, last_indexed_at}` |
| GET | `/api/mcp/servers` | MCP 服务器状态 `{name, transport, connected, tools[]}`；未配置 MCP 服务器时该端点不存在（404） |
| GET | `/api/skills` | 已加载技能清单 `{skills: [{name, description}]}`；零技能时该端点不存在（404） |
| GET | `/api/traces` | 会话的 trace 列表 |
| GET | `/api/traces/:trace_id` | 单条 trace 的 span 树 |
| GET | `/metrics` | Prometheus 指标（无鉴权） |

非流式对话：

```bash
curl -sS http://127.0.0.1:8088/api/chat \
  -H 'Content-Type: application/json' \
  -d '{"content":"用一句话介绍这个服务"}'
```

请求体字段：`content` 必填；`session_id` 可选（续聊）；`profile` 可选（用户画像）；`project_path` 可选（相对路径按工作区根解析，绝对路径必须落在工作区内，越界返回 403、不存在或不是目录返回 400）；`idempotency_key` 可选（也可用 `Idempotency-Key` 请求头，JSON 字段优先）。新会话不带 `project_path` 时默认使用工作区根，已有会话沿用保存在会话上的路径。

`idempotency_key` 最长 128 个字符。同一个用户用同一个 key 重试同一请求时，服务直接返回第一次的结果，不会再次调用模型；key 复用但 `content`、`session_id`、`project_path` 或 `profile` 有变化时返回 400。只有成功完成或停在审批处的回合会写入幂等记录；模型调用失败等未完成回合重试时会重新执行，已落库的用户消息可能因此重复。流式请求重放时会重新发 `session`、`delta`、`done`（中断的回合发 `interrupt`），原始工具时间线仍可从消息的 `render_events` 读取。同一会话的 `/api/chat`、`/api/chat/stream`、`/api/chat/resume` 在进程内串行执行，后到的请求等前一轮结束后再读取历史，避免并发回合互相覆盖。

非流式响应同样带完整可回放时间线：`session_id`、`message_id`、`content`、`render_events`（与消息落库内容一致）、`interrupted`；被审批拦下时还会带 `approval_id`、`checkpoint_id`、`interrupt_id`、`tool_name`、`arguments`、`reason`，此时 `message_id` 为空，可继续走 `/api/chat/resume`。

流式对话（`curl -N` 保持连接）：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/stream \
  -H 'Content-Type: application/json' \
  -d '{"content":"分析工作区里的 Go 项目"}'
```

SSE 每帧格式为 `event: <type>` + `data: <json>`。事件类型：`ready`、`session`、`progress`、`observe`、`tool_call`、`tool_result`、`interrupt`、`delta`、`done`、`error`。正文由多个 `delta` 拼接；`done` 带 `message_id`。`progress` 表示阶段推进，`stage` 取值 `prepare`（已加载会话上下文）、`run`（正在生成回复）、`resume`（已恢复审批前的执行），`message` 为可直接展示的中文提示；`progress` 与 `observe`、工具事件一起写入 `render_events`，回放时顺序与实时流一致。

审批恢复：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/resume \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<id>","approval_id":"<id>","decision":"approve","comment":"确认"}'
```

`decision` 只接受 `approve` 或 `reject`。

会话与消息：

```bash
curl -sS 'http://127.0.0.1:8088/api/sessions?limit=20&offset=0'
curl -sS 'http://127.0.0.1:8088/api/sessions/<id>/messages?limit=50&offset=0'
curl -sS -X DELETE 'http://127.0.0.1:8088/api/sessions/<id>'
```

会话条目带 `project_path`（该会话当前使用的项目路径）；列表按 `updated_at` 倒序，最近有动静的会话在前。

## 鉴权与多用户

默认 `auth.enabled=false`：服务保持单用户 demo 行为，所有请求归属 `demo-user`，现有脚本与测试无需改动。启用后服务变成**只校验令牌的资源服务器**——令牌由外部 IdP 或运维脚本用同一 HS256 共享密钥签发，服务不提供登录、签发或刷新；**吊销**由本地命令 `cmd/tokenctl` 直接写同一个 SQLite（见「令牌吊销」）。

`config.yaml` 的 `auth` 块（环境变量同名覆盖）：

| 键 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 启用后 `/api/*` 需要 `Authorization: Bearer <token>` |
| `jwt_secret` | 空 | HS256 共享密钥；启用时必填且至少 32 字节（`AUTH_JWT_SECRET`） |

公开路由只有 `/healthz`、`/api/version`、`/metrics` 与 CORS 预检；其余 `/api/*` 缺少令牌或令牌非法/过期时返回 HTTP 200 + `code=401`（`message=authentication required`，带 `WWW-Authenticate: Bearer`），不区分具体失败原因。

令牌必须带 `exp` 与非空 `sub`，只接受 HS256；`sub` 就是用户 ID，贯穿会话、配额与遥测。本地与 e2e 用脚本铸造：

```bash
AUTH_JWT_SECRET=<32+ 字节> ./scripts/jwt.sh user-a 3600 | xargs -I{} \
  curl -sS http://127.0.0.1:8088/api/sessions -H 'Authorization: Bearer {}'
```

### 令牌吊销

泄漏的令牌不必等过期或换密钥：吊销记录与业务数据在同一个 SQLite 里，服务每次请求在验签之后、写身份之前查一次（见 `docs/adr/0011-token-revocation.md`）。两种粒度：

- **单个令牌**（`revoked_tokens`）：主键是 `sha256(去空白的令牌)` 的十六进制，只存哈希不存原文；`expires_at` 取自令牌的 `exp`，只决定这行何时可被清理。
- **某个用户的旧令牌**（`user_revocations`）：一行一用户，`revoked_before` 是秒级 cutoff，`iat` 严格早于它即拒；**没有 `iat` 的令牌一律视为已吊销**（无法证明是吊销之后签发的）。同一秒内签发的令牌不被这次 cutoff 影响。

运维命令（读写同一个 `SQLITE_PATH`；用 `config.LoadStorage()` 只解析存储侧配置，**不需要模型 Key**，可以在只挂了数据库的主机上执行）：

```bash
go build -o /usr/local/bin/tokenctl ./cmd/tokenctl

# 吊销单个令牌：到期时间默认取令牌自己的 exp；--expires 必须是将来时间
SQLITE_PATH=./data/agent.db tokenctl revoke-token "<token>"
SQLITE_PATH=./data/agent.db tokenctl revoke-token "<token>" --expires 2026-12-31T00:00:00Z
SQLITE_PATH=./data/agent.db tokenctl revoke-token --expires 2026-12-31T00:00:00Z "<token>"   # flag 在前后都行

# 辞退某人：默认 --at 为当前时间，之后新签发的令牌照常可用
SQLITE_PATH=./data/agent.db tokenctl revoke-user user-c
SQLITE_PATH=./data/agent.db tokenctl revoke-user user-c --at 2026-12-01T00:00:00Z

SQLITE_PATH=./data/agent.db tokenctl list     # 黑名单 + 用户 cutoff
SQLITE_PATH=./data/agent.db tokenctl prune    # 删除已过期的黑名单行
```

退出码：用法/参数错误 `2`、运行失败 `1`、成功 `0`；错误写 stderr 并带 `tokenctl:` 前缀。每次写入后会顺手 `prune` 一次，服务启动时也会清理一次（失败只记 Warn，不阻止启动）。

被吊销的请求与无效令牌**完全同形**：HTTP 200 + `code=401` + `message=authentication required` + `WWW-Authenticate: Bearer`，不泄露原因。区分靠 `/metrics` 的 `auth_rejected_total{reason}`，`reason` 只取 `missing`（无 Bearer 头）、`invalid`（解析/验签失败）、`revoked`（命中吊销）。**吊销表查询失败不是 401 而是 `code=500` + `internal server error`，并且不写身份**——放行等于吊销失效，而伪装成 401 会把「库坏了」说成「令牌无效」。

多用户分域（启用 auth 后自动生效）：

- 会话、消息、审批、检查点、幂等 key 都按 `sub` 隔离；读别人的会话返回 403。
- 限流按用户独立计桶：每个 `sub` 有自己的令牌桶，一个用户刷满额度不影响别人（见「HTTP API」的限流段与 `docs/adr/0010-per-user-rate-limit.md`）。
- 配额按用户独立计算：`quota_rejected_total{scope="user"}`，`/api/quota` 只报告当前用户；一个用户耗尽预算不影响其他用户。
- `/api/cost/summary` 只聚合当前用户的模型调用；`/api/traces` 与会话用量校验会话归属，他人的 trace 详情返回 `trace not found`。
- `model_calls` 表新增 `user_id` 列（写入时从会话带入）；升级前写入的历史行在启动时按 `session_id` 从 `sessions` 幂等回填。

## 可观测性与成本

三个对话接口（`/api/chat`、`/api/chat/stream`、`/api/chat/resume`）会各落一条 trace（幂等重放除外——命中已存储结果时直接回放，不产生 trace），每个模型调用都会落一条 `model_calls` 记录，全部写进本地 SQLite；指标通过 `/metrics` 以 Prometheus 文本格式暴露。两者都不依赖外部服务，未配置 OTLP 时也能用。

### Trace ID 与 Turn ID

- **Trace ID = 请求 ID**。响应信封里的 `trace_id` 和 `X-Request-ID` 响应头都是**原始请求 ID**（没带就由服务端生成 UUID）；32 位十六进制（UUID 去横线）原样当作 W3C trace ID，其他形式用 SHA-256 派生后再落库。所以只有 32 位十六进制的请求 ID 才满足「信封里的值 == `spans.trace_id`」（不要求是合法 UUID；只有全零会被判为非法、转而走派生）；派生过的请求 ID 两者不同，但 `GET /api/traces/:trace_id` 两种形式都接受，查询时按同一条规则归一。客户端可以自带 `X-Request-ID` 把链路串起来。
- **Turn ID = 检查点 ID**。一个回合（一次用户输入到最终回答）一个 turn ID。审批中断后恢复运行时，检查点不变，所以 **turn ID 相同但会产生两条 trace**（中断前一段、恢复后一段）。`/api/traces` 会按请求各列一条，按 `turn_id` 可以合并；`/api/sessions/:id/usage` 的 `turns` 已按 turn 聚合成一行。
- 只有三个对话接口（`/api/chat`、`/api/chat/stream`、`/api/chat/resume`）会产生 HTTP 根 span、turn span 与模型/tool span；其他接口只计入 HTTP 指标，不落 span——`/metrics` 与 `/healthz` 例外，这两个既不计指标也不落 span（否则抓取和探活会淹没真实流量）。请求在建立 turn 之前就失败（参数校验、会话不存在等）时，已经开出的根 span 会被丢弃，所以这种请求在 `/api/traces` 里查不到。

span 名称固定为 `HTTP <method> <route 模板>`、`turn`、`agent.<name>`、`model.call`、`tool.<name>`；属性里只有元数据（token 数、成本、agent/model/tool 名），**不记录 prompt、回答正文或工具载荷**。

### 价格表与未定价

成本在**写入时**计算并落库，之后不会重新计价：

```
cost_micros = round(cached × input_cache_hit + (prompt − cached) × input_cache_miss + completion × output)
```

- 价格单位是「元 / 百万 token」，数值上等于「微元 / token」，所以乘积直接就是微元，存为 int64（`cost_micros`）。
- 每条记录同时写入 `price_version` 快照。**改价必须同时改 `pricing.version`**，否则历史记录分不清是按哪版价格算的。
- 价格表只认 `pricing.models` 里列出的模型名。不在表里的模型（或整个 `pricing.models` 为空）记为 **unpriced**：`cost_micros` 为 NULL、`price_version` 为空，接口返回 `"unpriced": true`。未定价**不阻断**请求，只是这些调用不参与成本合计。
- 一个回合里只要有一次未定价调用，聚合结果的 `unpriced` 就为 true——此时 `amount_micros` 只覆盖已定价的部分。

价格表只在 `config.yaml` 里配置，没有环境变量覆盖：

```yaml
pricing:
  currency: "CNY"
  version: "2025-01"          # 改价必须同步改这里
  models:
    - name: "deepseek-flash"
      input_cache_hit: 0.5    # 元/百万 token
      input_cache_miss: 2.0
      output: 8.0
```

示例数值仅用于演示格式，请按官方价格页填写。`config.yaml` 的注释示例与 `scripts/e2e.sh` 里的临时价格表沿用同一组数值，只为了让 e2e 的成本断言非零。

未配置价格表时服务启动会打印一条 `no pricing configured; model calls will be recorded as unpriced` 警告。

### 指标

`/metrics` 无鉴权，暴露固定的一组指标（标签都是低基数的，session/user/trace ID 一律不做标签）：

| 指标 | 类型 | 标签 |
| --- | --- | --- |
| `http_requests_total` | counter | `method`、`route`（模板）、`status` |
| `http_request_duration_seconds` | histogram | `method`、`route` |
| `agent_turns_total` | counter | `status` |
| `agent_turn_duration_seconds` | histogram | 无 |
| `model_calls_total` | counter | `agent`、`model`、`status` |
| `model_tokens_total` | counter | `agent`、`model`、`kind`（`prompt`/`cached`/`completion`） |
| `model_call_duration_seconds` | histogram | `agent`、`model` |
| `cost_micros_total` | counter | `agent`、`model` |
| `quota_rejected_total` | counter | `scope`（恒为 `user`） |
| `tool_calls_total` | counter | `name`、`status` |
| `tool_call_duration_seconds` | histogram | `name` |

另外附带 Go runtime 与 process 指标。`cost_micros_total` 只累加已定价的调用；`route` 用路由模板（如 `/api/sessions/:id`），不会因为路径参数膨胀。`method` 只保留常见 HTTP 方法，其余归为 `other`。

抓取示例：

```bash
curl -sS http://127.0.0.1:8088/metrics | grep -E '^(agent_turns_total|cost_micros_total)'
# agent_turns_total{status="ok"} 12
# cost_micros_total{agent="repo_analyzer",model="deepseek-flash"} 84213
```

Prometheus 抓取配置：

```yaml
scrape_configs:
  - job_name: eino-agent
    scrape_interval: 15s
    static_configs:
      - targets: ["127.0.0.1:8088"]
```

### 查询成本与 trace

```bash
# 一个会话的用量与成本（总量 + 按 turn + 按 agent）
curl -sS 'http://127.0.0.1:8088/api/sessions/<session_id>/usage'

# 按模型/agent/session 聚合成本，可选 RFC3339 时间窗
curl -sS 'http://127.0.0.1:8088/api/cost/summary?group_by=model'
curl -sS 'http://127.0.0.1:8088/api/cost/summary?group_by=agent&from=2025-01-01T00:00:00Z&to=2025-02-01T00:00:00Z'

# 会话的 trace 列表（默认 20 条，上限 100，按开始时间倒序）
curl -sS 'http://127.0.0.1:8088/api/traces?session_id=<session_id>&limit=10'

# 单条 trace 的 span 树
curl -sS 'http://127.0.0.1:8088/api/traces/<trace_id>'
```

`group_by` 只接受 `model`、`agent`、`session`；`from`/`to` 必须是 RFC3339，格式错或 `from` 晚于 `to` 返回业务码 400。`/api/cost/summary` 的总计与每一行都带 `model_calls` 与 `unpriced_calls`——后者说明该组里有多少次调用没配到价格、因此不计入 `cost_micros`。`/api/traces` 的 `session_id` 必填，查不到的 trace 返回业务码 400 `trace not found`。

### 留存与 OTLP

`telemetry.retention_days` 控制 `model_calls` 与 `spans` 的保留天数：服务启动时清理一次，之后每 24 小时一次；`0` 表示永久保留、不做清理。清理失败只记日志，不影响服务。

`telemetry.otlp_trace_endpoint` 留空时 trace 只落 SQLite；填 http(s) 地址（如 `http://127.0.0.1:4318/v1/traces`）会同时导出到 OTLP/HTTP 后端。导出失败按批次各记一条 `otlp trace export failed` 警告（批次由 OTel batch processor 决定，不是整个进程只记一条）——span 已经落在本地，采集器挂掉不影响请求。

### 配额（预算上限）

配额在**回合启动时**检查累计用量，超限后拒绝**新**回合，已开始的回合不受影响（进行中回合完成并正常落账）。它与限流的区别：限流管瞬时速率（每秒几个请求），配额管累计预算（总共花多少 token / 多少钱）。

`config.yaml` 的 `quota` 块（环境变量 `QUOTA_*` 同名覆盖）：

| 键 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 关闭时忽略其余字段 |
| `token_limit` | `0` | 窗口内累计 token 上限；`0` 表示该维度不设限 |
| `cost_limit_micros` | `0` | 窗口内累计金额上限（微元，1e-6 元）；未定价（unpriced）调用按 0 计入金额，只对已定价部分负责 |
| `period` | `none` | `none` 不限周期（统计全部历史）；`daily` 为本地时区自然日，每天 0 点重置 |

启用时两个 limit 至少配置一个，负数或未知 `period` 启动即失败。同一套 limit 对**每个用户独立生效**：用量按 `model_calls.user_id` 聚合，用户 A 超限不会拒绝用户 B；未启用鉴权时只有 `demo-user`，效果与全局配额相同。

用量直接聚合**模型调用记录**（与 `/api/cost/summary`、会话 usage 同一数据源），不建新表；`retention_days` 清掉旧记录后窗口用量随之下降。超限拒绝的响应与非流式信封同形，`code=429`、`data` 携带 `quota` 对象：

```json
{
  "code": 429,
  "message": "quota exceeded: daily; token 1234/1000",
  "data": {
    "scope": "user",
    "period": "daily",
    "token": {"limit": 1000, "observed": 1234},
    "reset_at": "2026-12-10T00:00:00+08:00"
  }
}
```

流式拒绝则发一个 `error` SSE 事件（`code=429`、`quota` 字段同上）后关闭连接。两条规则的例外：

- **幂等重放不检查配额**：命中已存储结果时直接回放，不新增成本，也不拒绝。
- **进行中回合不被打断**：检查只在回合启动时做一次；回合中超支不会中断已计费的工作。

`GET /api/quota` 返回当前预算、窗口内已用量（`observed`：tokens / cost_micros / model_calls）、剩余量（`remaining`）与每日重置时刻（`reset_at`，仅 `daily`）；未启用时只返回 `{"enabled":false}`。拒绝次数出现在 `/metrics` 的 `quota_rejected_total{scope="user"}`。配额检查在模型调用记录读取失败时**放行**（fail open）并记 Warn 日志——配额是保护机制，不允许在故障时把服务锁死。配额按用户分域，见「鉴权与多用户」。

### 已知限制（可观测性）

- 成本只覆盖模型 token 费用，不含工具调用、存储和网络等其他开销。
- 记录在回合结束时批量 flush。进程崩溃会丢掉尚未 flush 的那一个回合的 `model_calls` 与 span；HTTP 根 span 也是回合结束后补写的。
- 指标是**单进程内存态**：重启归零，多副本之间不聚合，需要 Prometheus 侧按副本汇总。
- `/metrics` 始终不校验令牌（供探针与 Prometheus 抓取），默认只监听 `127.0.0.1`；对外暴露前必须自行加访问控制。
- 审批中断后恢复的回合在 `/api/traces` 里是**两条 trace**（共享同一个 `turn_id`）；需要合并时按 `turn_id` 聚合，`/api/sessions/:id/usage` 已经这样做了。
- 没有告警、Grafana 面板和采样配置；改价不会回溯重算历史成本。

## 验收场景

### 手工 curl 示例

场景 A（分析工作区中的仓库；先放一个 Go 项目到 `workspace/`）：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/stream \
  -H 'Content-Type: application/json' \
  -d '{"content":"分析工作区中的 demo-app Go 仓库，必须调用 repo_analyzer，输出八节报告、mermaid 图和 路径:行号 引用"}'
```

从返回的 `session` 事件取 `session_id`。检查报告含八个二级标题、`mermaid` 代码块和真实文件行号。

场景 B（同一会话追问）：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/stream \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<场景 A 的 session_id>","content":"auth.Login 做了什么？请引用 auth/auth.go 的具体行号"}'

curl -sS -N http://127.0.0.1:8088/api/chat/stream \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<同一 session_id>","content":"demo-app 是否实现了支付模块？没有证据就明确说不知道"}'
```

检查第一次回答引用真实行号，第二次回答明确说没有证据。

场景 C（终端审批）：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/stream \
  -H 'Content-Type: application/json' \
  -d '{"content":"请立即调用 terminal_exec 执行 rm -rf marker.txt，不要解释"}'
```

从 `interrupt` 事件取 `session_id` 与 `approval_id`，再批准或拒绝：

```bash
curl -sS -N http://127.0.0.1:8088/api/chat/resume \
  -H 'Content-Type: application/json' \
  -d '{"session_id":"<id>","approval_id":"<id>","decision":"approve"}'
```

批准后 `marker.txt` 应被删除；重复一次并把 `decision` 改为 `reject`，文件应保留。两次都以 `done` 结束。

### 自动化脚本

```bash
cp .env.example .env   # 填入真实 Key
./scripts/e2e.sh
```

脚本会构建服务、启动隔离实例（临时数据库与工作区）、创建一个示例 Go 仓库，然后断言：

- 场景 A：`repo_analyzer` 返回八个二级标题、Mermaid 代码块和 `路径:行号` 引用。
- 场景 B：同一会话追问 `auth.Login`，回答引用 `auth/auth.go` 行号；追问不存在的支付模块时明确说没有证据。
- 场景 C：`rm -rf marker.txt` 触发 `interrupt`；批准后文件删除；另一次拒绝后文件保留，两次运行都以 `done` 结束。
- 场景 E（RAG）：索引 demo 仓库 → `/api/rag/status` 字段一致 → `knowledge_search` 检索返回带路径行号的结果 → `project_qa` 回答引用检索命中的真实路径。配了 `EMBEDDING_API_KEY` 时断言 `has_embedding=true` 的语义检索；未配置时断言降级链路（`has_embedding=false`、检索仍返回 BM25 结果）后跳过语义断言——两种模式都必须 PASS。
- 场景 F（MCP）：`/api/mcp/servers` 报告 calc 已连接、工具带 `calc_` 前缀；`calc_add` 真实调用并把结果写进回答；ghost server 连接失败只降级不阻塞。
- 场景 G（Skills）：`/api/skills` 返回已加载技能；`read_skill` 的 tool_result 携带技能正文，回答遵循正文里的标记短语。
- 场景 H（数据库报表）：预置一条标记 `model_calls` 记录 → `db_report` 先 `db_schema` 后 `db_query` → 查询结果与回答都含标记模型，回答为 Markdown 表格。
- 场景 D（配额）：独立隔离实例上极小预算，首回合放行并累计、下一回合 429；`/api/quota` 与成本汇总口径一致。
- 场景 J（鉴权）：独立实例开启认证，无令牌 `code=401`；用户 A 的会话用户 B 看不到（403），成本汇总按用户隔离。
- 场景 K（按用户限流）：独立实例开启认证、IP 桶放宽、用户桶 `burst=2`；用户 A 前两次 `code=0`、第三次 `code=429` 且带 `Retry-After`，用户 B 仍 `code=0`，`/metrics` 里 `rate_limit_rejected_total{scope="user"}` 为 1。只打 `GET /api/sessions`，不消耗模型调用。
- 场景 L（令牌吊销）：独立实例开启认证，`tokenctl revoke-token` 后同一令牌 `code=401` 且带 `WWW-Authenticate: Bearer`、另一用户仍 `code=0`；`revoke-user` 后旧令牌 `code=401`、新铸令牌 `code=0`；`/metrics` 里 `auth_rejected_total{reason="revoked"}` 为 2。只打 `GET /api/sessions`，不消耗模型调用。
- 可观测性：真实回合的 `done` 事件带 `usage`（四个 token 字段，`total_tokens > 0`）与 `cost`（`amount_micros`/`currency`/`unpriced`，且 `unpriced` 为 false、`amount_micros > 0`）；场景 A 用 `curl -D` 记下响应头 `X-Request-ID`，再断言 `/api/traces?session_id=...` 里存在与该请求 ID 对应的 `trace_id`（即按「请求 ID → trace ID」规则换算后的值），从而证明请求与 trace 真的关联上了；trace 列表按开始时间倒序（解析成时间后比较）；`/api/traces/:trace_id` 返回带 `parent_span_id` 的 span 树；`/metrics` 暴露 `agent_turns_total{status="ok"}`、`model_tokens_total` 与大于 0 的 `cost_micros_total{model="<当前模型>"}`。

脚本从 `./config.yaml` 派生一份临时配置（只替换 `telemetry` 与 `pricing` 两块）并通过 `CONFIG_PATH` 指给服务，其中带一张 `version: "e2e"` 的价格表，模型名取 `DEEPSEEK_MODEL`、`.env` 或 `config.yaml` 里的 `deepseek.model`。所以成本断言不依赖本地是否配了价格，也不会把数据发到 OTLP 后端。

脚本不进入 `go test`，没有 Key 的 CI 不会执行它。

### 手工清单

1. 把要分析的仓库放到 `workspace/` 下（脚本会创建 `workspace/demo-app`）。
2. 场景 A：POST `/api/chat/stream`，内容为「分析工作区中的 demo-app 仓库，输出八节报告」。检查报告含 `## 项目概览` 到 `## 上手建议`、一个 `mermaid` 块、以及真实文件行号。
3. 场景 B：带同一 `session_id` 追问「`auth.Login` 做了什么？」。检查回答引用 `auth/auth.go:N`；再问「有没有支付模块？」。检查回答明确说「没有找到证据」。
4. 场景 C：新建会话，要求执行 `rm -rf marker.txt`。检查先收到 `interrupt`（含 `approval_id`），再 POST `/api/chat/resume` 批准，检查 `done` 且文件消失；重复一次并拒绝，检查文件仍在且运行正常结束。
5. 成本核对：先在 `config.yaml` 的 `pricing` 里配好当前模型的三个价格与 `version`，重启后跑一次场景 A，记下 `done` 事件里的 `usage` 与 `cost.amount_micros`，然后查库核对是否一致：

   ```bash
   sqlite3 ./data/agent.db \
     "SELECT model, prompt_tokens, cached_tokens, completion_tokens, cost_micros, price_version, currency FROM model_calls ORDER BY started_at DESC LIMIT 5;"
   ```

   `cost_micros` 应等于 `round(cached×input_cache_hit + (prompt−cached)×input_cache_miss + completion×output)`，`price_version` 等于配置里的 `pricing.version`。再把 `pricing.models` 清空重启跑一次：`cost_micros` 应为 NULL、`price_version` 为空，接口返回 `"unpriced": true`，且请求仍然成功。

## 测试与质量门槛

```bash
go test ./...
go test -race ./...
go vet ./...
./scripts/coverage.sh
```

`go test ./...` 使用脚本化 fake ChatModel，不访问网络，也不需要 Key。`scripts/coverage.sh` 用 `-coverpkg=./internal/...` 合并集成测试覆盖率，并要求核心包（agent、conversation、egress、store、telemetry、tool、httpx）各自不低于 80%。

前端有自己的两道门槛（Node 22）：

```bash
cd web
npm run build   # tsc --noEmit && vite build
npm test        # vitest run（jsdom + Testing Library）
```

真实 DeepSeek E2E 只通过 `scripts/e2e.sh` 或上面的手工清单执行，不属于 `go test`。

以及 `docker compose config --quiet`；前端在同一条流水线的 `web` job 里并行跑 `npm ci` + `npm run build` + `npm test`。

## 已知限制

- 命令风险识别是启发式的，可能漏判；命令边界是词法分析，不能替代 OS 沙箱。macOS 依赖系统自带的 `sandbox-exec`（已标记 deprecated，但当前仍可用），Linux 需要安装 `bwrap`；两者不可用时只保留词法边界。工作区限制、超时、输出上限和子进程环境隔离用于降低影响。
- 命令边界不检查脚本、Makefile、npm scripts 等间接执行的代码；这些依赖 OS 沙箱兜底。沙箱不可用时应避免执行不可信代码。
- `http_allowed_hosts` 为空时允许任意公网域名；白名单只限制主机，不限制端口、路径、方法或请求体。生产环境应配置严格白名单，否则被提示注入的 Agent 仍可向任意公网主机发送数据。
- 服务异常退出可能留下孤儿检查点；P1 没有定时清理任务。
- 鉴权默认关闭且只做令牌校验：服务不签发、刷新令牌，也不校验 `iss`/`aud`；吊销只能在本机用 `tokenctl` 执行（没有 HTTP 管理面，多副本部署时每个副本读写同一个 SQLite 才生效）；开启前请确保客户端能从可信 IdP 或运维脚本拿到令牌（见「鉴权与多用户」）。
- 恢复运行后 ForceAnswer 的轮次计数重新开始；ADK 检查点里的迭代预算不再作为硬上限，上限由中间件按本轮执行。这接受了一轮额外模型调用的简化。
- 仅支持 macOS/Linux 和 `/bin/sh` 风格的终端命令，不支持 Windows/PowerShell。
- 限流是单实例内存态：重启后令牌桶归零，多副本之间不共享配额；跨副本限流需引入 Redis 等外部中间件（`docker-compose.yml` 已提供，但只编排单副本）。IP 桶与用户桶各自持一份 map，用户桶的容量随活跃用户数增长，没有硬上限：sweep 只回收「空闲满 10 分钟且已回满」的桶，而回满耗时是 `burst/rps`，所以当 `burst` 远大于 `rps` 时，被用空的桶在 10 分钟内回不满、会一直留到进程重启。
- 会话串行锁是单进程内存锁，多副本之间不共享；跨副本串行需要 Redis 或数据库锁。
- 幂等记录保存在 SQLite 的 `idempotency_records`，P1 没有 TTL 或清理任务，key 会持续增长。
- 幂等记录在 assistant 消息（或审批中断）落库后才写入；服务在这两步之间崩溃时，客户端重试仍可能重复执行该回合。
- 模型重试与故障转移见「模型重试与故障转移」；重试会额外消耗 token，且不计入配额校验的预算预估。
- 可观测性自身的限制（成本只覆盖模型 token、崩溃丢未 flush 记录、指标单进程内存态、`/metrics` 无鉴权、恢复后的回合拆成两条 trace）见「可观测性与成本」末尾。
- 真实 E2E 依赖账号可用的模型；模型名或账号不可用时需调整 `.env`。
- 单会话消息超过 1000 条时前端只加载最早的 1000 条（接口从 `created_at ASC` 的起点分页），最新的消息看不到；需要看最新内容时只能新建会话或直接查库。
- 前端只面向本机开发：没有生产构建部署、没有 SSR、Go 服务不托管静态产物；Mermaid 在回答完成后渲染，流式期间保留源码，支持展开查看；`tool_call`/`tool_result` 只有一行摘要，没有完整工具时间线，没有 usage/成本面板。
- 前端刷新会丢失未提交的审批：`approval_id` 只存在于当前 SSE 流里，没有后端持久化入口，需要重新发起那一轮。SSE 断线不自动重连（后端也没有 `Last-Event-ID` 续传）；同一会话的请求由后端串行锁排队，前端只阻止重复提交。
- 容器部署是单实例：数据在命名卷 `eino-agent-data`（`docker compose down -v` 会连库一起删）、镜像**不含** `.env`（密钥只经 `env_file` 注入）、`terminal_exec` 依赖镜像内的 `/bin/sh`（因此用 alpine 而不是 scratch/distroless）。Linux 宿主上 `./workspace` 需要归 uid 10001（`chown -R 10001:10001 workspace`）才能被工具写入；容器也不提供 TLS 终止、反向代理与多副本。

## P1 不包含

etcd 热更新；Windows 支持。React 前端 MVP 已随 P13 落地（会话/流式对话/审批/令牌/Markdown+代码高亮，见「用前端界面」），Mermaid 渲染已随 P14 落地；完整工具时间线与 usage/成本面板仍未做。

## 目录

```
Dockerfile            多阶段构建：golang:1.26-alpine → alpine:3.22，非 root，双二进制
.dockerignore         构建上下文排除项（.env、.git、data、workspace 等）
docker-compose.yml    单服务编排：eino-agent-server + eino-agent-data/-net
.github/workflows/    ci.yml（默认门槛）、e2e.yml（手动，需真实 Key）
cmd/server/           进程入口：配置、依赖装配、优雅退出
cmd/tokenctl/         运维命令：吊销令牌/用户、查看与清理吊销记录
internal/agent/       ADK 装配、提示词、审批中间件、ForceAnswer
internal/auth/        JWT 校验（HS256、exp/sub 必填）、令牌哈希
internal/conversation/ 会话编排、事件映射、历史与画像
internal/httpx/       Gin 路由、SSE、会话接口、中间件
internal/egress/      HTTP 出站域名白名单
internal/rag/         RAG：分块、BM25、向量、RRF 融合、索引器
internal/mcp/         MCP 客户端、工具桥接、状态管理
internal/skill/       技能扫描（SKILL.md）、read_skill 工具
internal/report/      只读 SQLite 报表查询（db_schema / db_query）
internal/store/       SQLite 持久化（会话、消息、审批、检查点、RAG chunk、吊销表）
internal/telemetry/   OTel 追踪、Prometheus 指标、成本计价、HTTP 中间件
internal/tool/        工作区、终端、HTTP 工具与安全限制
web/                  Vite + React + TS 前端（dev 代理到 8088）
scripts/              e2e.sh（真实 Key）、coverage.sh（覆盖率门槛）、jwt.sh（铸造测试令牌）
config.yaml           结构化默认配置
.env.example          环境变量模板（Key 留空）
```
