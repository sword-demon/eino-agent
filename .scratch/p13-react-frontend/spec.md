# P13 React 前端（MVP：聊天 + 审批）

Status: resolved

## Problem Statement

P1 清单里剩下的第一项是「React 前端与 Markdown/Mermaid 渲染、审批弹窗」（README:701），而仓库至今没有任何前端代码：只有 Gin 提供的 JSON/SSE 接口，验收全靠 curl 与 `scripts/e2e.sh`。这带来四个具体缺口：

1. **没有可用的对话界面**：新建会话、续聊、切换会话、删除会话都只能手写 curl；`GET /api/sessions` 的 `updated_at DESC` 排序、`title` 自动生成这些产品行为在界面上完全不可见。
2. **流式输出无法阅读**：`/api/chat/stream` 的 `delta` 需要客户端按帧拼接，`progress`/`observe`/`tool_*` 事件是「Agent 在干什么」的唯一信号；目前只能在终端里 `curl -N` 看。
3. **审批闭环缺失**：`terminal_exec` 的危险命令会中断并返回 `interrupt`，需要把 `approval_id` + `decision` 送回 `/api/chat/resume`；没有界面就只能等令牌过期或手写 POST。
4. **报告不可读**：`repo_analyzer`/`project_qa` 的输出是 Markdown（含代码块、表格），`GLOSSARY` 里也把「render_events」定义为可回放时间线；纯文本渲染等于丢掉主要价值。

## Solution

在仓库根新建 `web/`，用 Vite + React + TypeScript 做一个**只跑在开发服务器上**的单页应用（dev proxy 到 `127.0.0.1:8088`，不动 Go 代码、不动镜像、不开 CORS）：

- **通信层**（`web/src/api`）：统一信封解析（HTTP 恒 200，业务看 `code`）；`fetch` + `ReadableStream` 自己切 SSE 帧（`EventSource` 无法带 `Authorization`，且 401/限流是 JSON 信封而不是 `text/event-stream`，必须先看 `Content-Type`）。
- **会话区**：会话列表（标题、`updated_at`、`project_path`）、分页「加载更多」、新建会话、删除（软删）、切换会话。
- **对话区**：消息时间线（历史 `content` + `render_events` 回放，跳过 `ready`/`session`/`done`）、发送消息、流式 `delta` 拼接、`progress`/`observe` 状态行、Markdown + GFM + 代码高亮渲染。
- **审批**：收到 `interrupt` 弹出审批框（工具名、参数、原因），approve/reject + 备注，调用 `/api/chat/resume` 并继续消费同一条 SSE 流。
- **认证与错误**：401 时弹令牌输入（localStorage 持久化，请求带 `Authorization: Bearer`）；限流 429 展示 `Retry-After` 并禁用发送；SSE `error` 事件与配额 `quota` 对象给出可读提示。

## User Stories

1. 作为本机用户，我打开 `http://localhost:5173` 就能看到会话列表并发起对话，不用记 curl 参数。
2. 作为用户，我能看着回答逐字出现，并在等待时看到「已加载会话上下文 / 正在生成回复」这类阶段提示。
3. 作为用户，Agent 要执行危险命令时我能看到工具名、参数与原因，并明确批准或拒绝；决定后对话继续而不是卡死。
4. 作为用户，报告里的标题、列表、表格、代码块能正常阅读，代码有语法高亮。
5. 作为开启 `auth.enabled` 的部署者，我能粘贴 Bearer 令牌后正常使用；令牌过期时界面提示我重新输入。
6. 作为维护者，前端有 `npm run build` 与 `npm test` 两道门槛，CI 里与 Go 并行跑。

## Decisions

- **D1 技术栈固定为 Vite 8 + React 19 + TypeScript 7，落在 `web/`**：与仓库「短、小写、单词」的目录风格一致；不引 Next.js（会与 Gin 的服务端职责重叠），不引 UI 框架/状态库（MVP 用 `useState`/`useReducer` 足够）。包管理器用 npm，提交 `package-lock.json` 以便 `npm ci`。
- **D2 SSE 用 `fetch` + `ReadableStream` 自解析，不用 `EventSource`**：`EventSource` 不能设置 `Authorization`，且服务端在中间件拒绝时返回的是 `application/json` 信封（401/限流 429）而不是事件流；解析器必须先看 `Content-Type`，再按 `\n\n` 切帧、读 `event:`/`data:`。
- **D3 认证只做「粘贴令牌」**：令牌存 `localStorage`，请求统一加 `Authorization: Bearer`；收到 `code=401` 弹出输入框，清空即回落到 `demo-user`。不做登录页、不做刷新令牌（服务端也不签发）。
- **D4 首期范围是「聊天 + 审批」**：会话列表/新建/切换/删除、流式对话、Markdown（GFM + 代码高亮）、`progress`/`observe` 状态行、审批弹窗与 resume、401/429/SSE `error` 的错误呈现。**Mermaid 渲染、完整工具时间线（`tool_call`/`tool_result` 详情）、usage/成本面板留到下一阶段**。
- **D5 历史消息一次加载完（分页循环，上限保护）**：`GET /api/sessions/:id/messages` 是 `created_at ASC` + `limit≤200`，为拿到最近内容需要循环 `offset` 直到 `has_more=false`（最多 5 页 / 1000 条，超出提示「更早的消息未加载」）。会话列表每页 20 条，界面上「加载更多」。
- **D6 不引入路由库**：单页状态机（`sessionId | null` + `view`），刷新回到会话列表；URL 不带参数（MVP 取舍，写进已知限制）。
- **D7 样式手写 CSS 变量，跟随 `prefers-color-scheme`**：无 Tailwind/组件库；两栏布局（会话侧栏 + 对话区），代码与元信息用等宽字体，单一强调色。要求「可读、克制、不模板化」，不使用渐变、玻璃拟态、卡片堆叠。
- **D8 质量门槛**：`npm run build`（`tsc --noEmit` + `vite build`）与 `npm test`（`vitest run`，jsdom + Testing Library）双绿；CI 新增 `web` job（`actions/setup-node@v4`，`node-version: 22`，`cache-dependency-path: web/package-lock.json`），与 Go 三个 job 并行。不引 ESLint（类型检查已覆盖 MVP 的主要风险），写进 ADR。
- **D9 明确不做**：Mermaid、工具时间线详情、usage/成本与配额面板、会话搜索/重命名、消息级重试、断线自动重连、SSR/静态托管、Go 内嵌前端产物、Playwright/E2E 浏览器测试。

## Acceptance

- [x] `web/` 脚手架：`package.json`（含 `dev/build/test` 脚本）、`package-lock.json`、`tsconfig*.json`、`vite.config.ts`（`/api`、`/healthz`、`/metrics` 代理到 `127.0.0.1:8088`）、`index.html`、`src/main.tsx`。
- [x] `api` 层：信封解析（`code`/`message`/`data`/`trace_id`）、`Authorization` 注入、401/429 分支、SSE 解析器（分帧、心跳 `ready`、`error` 终止、半帧缓冲）；单元测试覆盖正常帧、跨 chunk 帧、JSON 信封回退、心跳。
- [x] 会话区：列表渲染（标题/时间/项目路径）、加载更多、新建会话（进入空态）、选择会话（加载历史消息）、删除（确认后调用 DELETE 并从列表移除）。
- [x] 对话区：历史消息与 `render_events` 回放（跳过 `ready`/`session`/`done`）、Markdown+GFM+代码高亮、发送消息（POST `/api/chat/stream`）、`delta` 拼接、`progress`/`observe` 状态行、`done` 后刷新会话元数据（标题、`updated_at`）。
- [x] 审批：`interrupt` 弹出审批框（工具名、参数、原因），approve/reject + 备注 → `/api/chat/resume` 流式续跑；拒绝后仍展示后续回答；重复提交被禁用。
- [x] 认证：401 时弹令牌输入并重试当前动作；令牌持久化在 `localStorage`；提供「清除令牌」入口。
- [x] 错误呈现：HTTP 200 + `code≠0`、限流 429（带 `Retry-After`）、SSE `error`（含配额 `quota`）都有可读提示，不吞错。
- [x] 门槛：`npm run build`、`npm test` 全绿；`npm run dev` 起得来，`curl http://localhost:5173/` 返回 HTML 且 `/healthz` 经代理可用。（评审期间另修了 issue 05 记录的**既有缺陷**：`internal/report` 把相对 `sqlite.path` 拼成 `file://./…` 导致 `go run ./cmd/server` 启动失败——它不是 P13 的代码问题，但挡住了 README 与前端的启动路径。）
- [x] 文档：README 前置条件（Node 22.22+）、快速开始补前端、`## 测试与质量门槛`、`## 已知限制`、`## P1 不包含` 收账（Mermaid 明确未做）、`## 目录`；`GLOSSARY.md` 新增 `### Frontend`；`docs/adr/0013-react-frontend-mvp.md`（14–22 行）；`.gitignore` 补 `web/node_modules`/`web/dist`/`*.local`；`.dockerignore` 补 `web/node_modules`。

## Out of Scope

- Mermaid 图表渲染、工具调用时间线详情、usage/成本与配额面板
- 登录/注册/令牌刷新、多用户切换 UI
- 会话搜索、重命名、消息级重试与断线重连
- SSR、静态托管、Go 内嵌前端产物、生产构建部署
- 浏览器 E2E（Playwright/Cypress）与视觉回归
