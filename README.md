# eino-agent（P1 核心闭环）

本地运行的代码学习 Agent 后端：Gin 提供 HTTP/SSE，Eino ADK 驱动主 Agent 与两个子 Agent，SQLite 持久化会话、消息、审批和检查点。P1 只交付后端，验收通过 curl 或 `scripts/e2e.sh` 完成。

## 架构

```
POST /api/chat[/stream]
        │
        ▼
conversation.Service ──► compose（主 Agent）
        │                    ├── repo_analyzer（只读分析，八节报告）
        │                    └── project_qa（基于证据的追问）
        │
        ├── project_scan / project_search / read_files   （工作区只读）
        ├── terminal_exec                                （命令边界 + OS 沙箱 + 危险命令审批）
        └── http_request                                 （SSRF 防护 + 域名白名单）
```

- 主 Agent 通过 AgentTool 调用 `repo_analyzer` 和 `project_qa`，子 Agent 只拿到只读工作区工具。
- `terminal_exec` 识别到破坏性命令时触发 Eino 中断，审批通过后恢复执行；拒绝则不执行。
- 每次流式运行都有 checkpoint；`/api/chat/resume` 用审批决定恢复。
- 配置分两层：`config.yaml` 放结构化配置，`.env` 放密钥和机器差异项。

## 前置条件

- Go 1.24+
- DeepSeek API Key（或兼容 OpenAI Chat Completions 的网关）
- 运行脚本需要 `curl` 和 `python3`
- 无需 Docker；macOS/Linux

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

## 配置

- `config.yaml`：端口、限流、CORS、SQLite、工作区、历史条数、Agent 迭代上限、工具限制、日志。
- `.env`：`DEEPSEEK_API_KEY` 必填；其余环境变量覆盖 YAML 的同名项。
- `CONFIG_PATH` 可指定其他 YAML 文件。

完整变量与默认值见 `.env.example`。常用项：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DEEPSEEK_API_KEY` | 空 | 必填 |
| `DEEPSEEK_BASE_URL` | `https://api.deepseek.com/v1` | OpenAI 兼容地址 |
| `DEEPSEEK_MODEL` | `deepseek-flash` | 模型名 |
| `SERVER_ADDR` | `127.0.0.1:8088` | 监听地址 |
| `RATE_LIMIT_ENABLED` | `true` | 是否启用按客户端 IP 的令牌桶限流 |
| `RATE_LIMIT_RPS` | `20` | 每个客户端每秒补充的令牌数 |
| `RATE_LIMIT_BURST` | `40` | 每个客户端的突发容量 |
| `CORS_ALLOWED_ORIGINS` | 空 | 允许的浏览器源，逗号分隔；空表示不启用 CORS |
| `CORS_ALLOW_CREDENTIALS` | `false` | 是否允许跨域请求携带凭据 |
| `CORS_MAX_AGE` | `12h` | 预检结果缓存时长 |
| `HTTP_ALLOWED_HOSTS` | 空 | `http_request` 出站域名白名单，逗号分隔；空表示允许任意公网域名 |
| `SQLITE_PATH` | `./data/agent.db` | 数据库文件 |
| `WORKSPACE_ROOT` | `./workspace` | 工具可访问的根目录；不存在时服务启动会自动创建 |
| `HISTORY_MAX_MESSAGES` | `20` | 每轮带给模型的历史消息数 |
| `AGENT_MAX_ITERATIONS` | `30` | compose 的迭代上限 |
| `AGENT_REPO_ANALYZER_MAX_ITERATIONS` | `20` | repo_analyzer 的迭代上限 |
| `AGENT_PROJECT_QA_MAX_ITERATIONS` | `10` | project_qa 的迭代上限 |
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

错误码：`0` 成功、`400` 请求非法、`401` 未认证、`403` 越权、`429` 限流、`500` 内部错误、`10000` 未知错误（保留，用于无法归类到上述错误码的失败）。

限流按客户端 IP（TCP 对端地址，不信任 `X-Forwarded-For`）使用令牌桶，默认每秒补充 20 个令牌、突发 40；超限时 HTTP 仍为 200，响应 `code=429` 并带 `Retry-After` 头，`/healthz` 与 `OPTIONS` 预检不计数。CORS 默认关闭；只有 `cors.allowed_origins` 中的源会收到 CORS 响应头，预检请求返回 204。令牌桶是单实例内存态，重启归零；多副本共享配额需要外部存储（如 Redis），P1 未引入。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 存活检查 |
| GET | `/api/version` | 版本与 Go 版本 |
| POST | `/api/chat` | 非流式一轮对话 |
| POST | `/api/chat/stream` | SSE 流式一轮对话 |
| POST | `/api/chat/resume` | 审批后恢复运行 |
| GET | `/api/sessions` | 会话分页列表 |
| GET | `/api/sessions/:id` | 会话详情 |
| GET | `/api/sessions/:id/messages` | 消息分页（含 `render_events`） |
| DELETE | `/api/sessions/:id` | 软删除会话 |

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

## 三个验收场景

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

脚本不进入 `go test`，没有 Key 的 CI 不会执行它。

### 手工清单

1. 把要分析的仓库放到 `workspace/` 下（脚本会创建 `workspace/demo-app`）。
2. 场景 A：POST `/api/chat/stream`，内容为「分析工作区中的 demo-app 仓库，输出八节报告」。检查报告含 `## 项目概览` 到 `## 上手建议`、一个 `mermaid` 块、以及真实文件行号。
3. 场景 B：带同一 `session_id` 追问「`auth.Login` 做了什么？」。检查回答引用 `auth/auth.go:N`；再问「有没有支付模块？」。检查回答明确说「没有找到证据」。
4. 场景 C：新建会话，要求执行 `rm -rf marker.txt`。检查先收到 `interrupt`（含 `approval_id`），再 POST `/api/chat/resume` 批准，检查 `done` 且文件消失；重复一次并拒绝，检查文件仍在且运行正常结束。

## 测试与质量门槛

```bash
go test ./...
go test -race ./...
go vet ./...
./scripts/coverage.sh
```

`go test ./...` 使用脚本化 fake ChatModel，不访问网络，也不需要 Key。`scripts/coverage.sh` 用 `-coverpkg=./internal/...` 合并集成测试覆盖率，并要求核心包（agent、conversation、store、tool、httpx）各自不低于 80%。

真实 DeepSeek E2E 只通过 `scripts/e2e.sh` 或上面的手工清单执行，不属于 `go test`。

## 已知限制

- 命令风险识别是启发式的，可能漏判；命令边界是词法分析，不能替代 OS 沙箱。macOS 依赖系统自带的 `sandbox-exec`（已标记 deprecated，但当前仍可用），Linux 需要安装 `bwrap`；两者不可用时只保留词法边界。工作区限制、超时、输出上限和子进程环境隔离用于降低影响。
- 命令边界不检查脚本、Makefile、npm scripts 等间接执行的代码；这些依赖 OS 沙箱兜底。沙箱不可用时应避免执行不可信代码。
- `http_allowed_hosts` 为空时允许任意公网域名；白名单只限制主机，不限制端口、路径、方法或请求体。生产环境应配置严格白名单，否则被提示注入的 Agent 仍可向任意公网主机发送数据。
- 服务异常退出可能留下孤儿检查点；P1 没有定时清理任务。
- P1 无鉴权、无多用户：所有请求固定使用 `demo-user`。
- 恢复运行后 ForceAnswer 的轮次计数重新开始；ADK 检查点里的迭代预算不再作为硬上限，上限由中间件按本轮执行。这接受了一轮额外模型调用的简化。
- 仅支持 macOS/Linux 和 `/bin/sh` 风格的终端命令，不支持 Windows/PowerShell。
- 限流是单实例内存态：重启后令牌桶归零，多副本之间不共享配额；跨副本限流需引入 Redis 等外部中间件（届时用 docker-compose 编排）。
- 会话串行锁是单进程内存锁，多副本之间不共享；跨副本串行需要 Redis 或数据库锁。
- 幂等记录保存在 SQLite 的 `idempotency_records`，P1 没有 TTL 或清理任务，key 会持续增长。
- 幂等记录在 assistant 消息（或审批中断）落库后才写入；服务在这两步之间崩溃时，客户端重试仍可能重复执行该回合。
- 无模型自动重试/故障转移。
- 真实 E2E 依赖账号可用的模型；模型名或账号不可用时需调整 `.env`。

## P1 不包含

React 前端与 Markdown/Mermaid 渲染、审批弹窗；RAG（Milvus、embedding、BM25/RRF）；MCP 客户端；Skills；数据库报表子 Agent；配额与成本记录；OTel/Trace；JWT 与多用户鉴权；etcd 热更新；容器化与 CI/CD；Windows 支持；模型自动重试与故障转移。

## 目录

```
cmd/server/           进程入口：配置、依赖装配、优雅退出
internal/agent/       ADK 装配、提示词、审批中间件、ForceAnswer
internal/conversation/ 会话编排、事件映射、历史与画像
internal/httpx/       Gin 路由、SSE、会话接口、中间件
internal/egress/      HTTP 出站域名白名单
internal/store/       SQLite 持久化（会话、消息、审批、检查点）
internal/tool/        工作区、终端、HTTP 工具与安全限制
scripts/              e2e.sh（真实 Key）、coverage.sh（覆盖率门槛）
config.yaml           结构化默认配置
.env.example          环境变量模板（Key 留空）
```
