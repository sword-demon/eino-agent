# React 前端 MVP 以 Vite 单页 + 手写 SSE 解析落地

P13 收掉 P1 清单里的第一项：仓库此前只有 JSON/SSE 接口，新建会话、读流式输出、审批危险命令都只能手写 curl。裁决为在 `web/` 新建一个**只跑开发服务器**的 Vite + React + TypeScript 单页应用，由 Vite 代理到 `127.0.0.1:8088`，不改 Go 代码、不改镜像、不开 CORS（D1）。

## Considered Options

- **Vite + React 19 + TS 落在 `web/` vs Next.js**：Gin 已经是服务端，再叠一层 SSR 会制造两套渲染职责；`web/` 与仓库「短、小写、单词」的目录风格一致，静态产物将来也可以直接托管（D1）。
- **`fetch` + `ReadableStream` 自解析 vs `EventSource`**：`EventSource` 不能设 `Authorization`；而且中间件拒绝（401、限流 429）发生在 SSE 建立前，返回的是 JSON 信封——解析器必须先看 `Content-Type`，再按空行切帧、缓冲半帧（D2）。
- **粘贴令牌 vs 登录页/刷新**：服务端不签发也不刷新令牌，前端只把 Bearer 存进 `localStorage` 并在 401 时要求重新粘贴，清空即回落到 demo-user（D3）。
- **首期范围「聊天 + 审批」vs 一次做全**：会话增删切换、流式对话、Markdown（GFM + 代码高亮）、阶段状态行、审批弹窗是可用性的下限；Mermaid、完整工具时间线、usage/成本面板留到下一阶段（D4）。
- **历史消息一次翻完 vs 只取最新一页**：接口是 `created_at ASC`，要看到最近的回答必须从最早翻起；每页 200 条、最多 5 页 1000 条，超出明确提示「更早的消息未加载」（D5）。
- **无路由 vs 路由库**：单页状态机（`sessionId | null`）足够，刷新回到会话列表；换来少一个依赖与一套 URL 语义（D6）。
- **手写 CSS 变量 vs UI 框架/原子类**：界面只需要两栏、列表、时间线与对话框；CSS 变量 + `prefers-color-scheme` 可控且不引入构建期依赖，配一个强调色、等宽字体给时间/路径/代码（D7）。
- **`tsc --noEmit` + `vite build` + `vitest` vs 加 ESLint**：类型检查覆盖 MVP 的主要风险，CI 的 `web` job 与三个 Go job 并行，不额外维护一套 lint 规则（D8）。

## Consequences

- **前端不进镜像、不进 `go test`**：产物只在 `dist/`，随时可弃；质量门槛是 `npm run build` 与 `npm test`（27 个用例，覆盖 SSE 分帧/心跳/错误、信封与鉴权分支、侧栏、流式、审批、401 重试）。
- **刷新即丢中断态**：`approval_id` 只在当前流里，刷新后无法续跑，界面在流异常结束时提示重新发起——把限制写在明处而不是假装能做。
- **SSE 的坑由解析器兜住**：一帧跨 chunk、多帧同 chunk、心跳 `ready`（`status=heartbeat`）都被显式处理，`error` 事件直接转成异常而不是静默结束。
- **不做**：Mermaid 渲染、工具时间线详情、usage/成本面板、登录与多用户切换、会话搜索/重命名、断线重连、SSR 与浏览器 E2E。