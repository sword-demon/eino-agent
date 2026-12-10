# 03: 对话区、流式渲染与 Markdown

**Spec:** [P13 React 前端](../spec.md)

**What to build:** 消息时间线、Markdown 渲染、发送与 SSE 流式展示、错误与限流提示。

**Blocked by:** 01, 02

**Status:** resolved

- [x] 时间线：历史 `MessageItem` 按序渲染（`role=user|assistant`），assistant 的 `render_events` 用于重建阶段/工具提示（只消费 `progress`/`observe`/`tool_call`/`tool_result`/`interrupt`，跳过 `ready`/`session`/`done`）；不做完整时间线详情（P13 范围）。
- [x] `Markdown` 组件：`react-markdown` + `remark-gfm` + `rehype-highlight`，外链 `target=_blank rel=noopener`；代码块有语言标签与浅色/深色主题下的可读配色；不渲染原始 HTML（默认行为，不额外开 `rehype-raw`）。
- [x] 发送：输入框（Enter 发送、Shift+Enter 换行）、发送中禁用输入并显示可取消状态（`AbortController`）；请求体只带 `content` 与当前 `session_id`（`project_path`/`profile` 不在 MVP 内）。
- [x] 流式：`session` 事件更新会话 id 与标题并刷新列表；`delta` 累加到当前 assistant 消息；`progress`/`observe` 显示为「状态行」（只保留最近一条，结束后淡出）；`done` 落地消息（`message_id`）并停止流。
- [x] 错误：HTTP 200 + `code≠0`、SSE `error`、限流 429（读取 `Retry-After` 显示秒数并临时禁用发送）、配额 `error.quota`（展示 `scope`/`period`/`token`/`cost` 摘要）都写成可读提示；不吞掉 `trace_id`（在错误详情里可复制）。
- [x] 并发：同一会话流式进行中再次提交被阻止，并提示「上一轮还在进行」。
- [x] 组件测试：用 mock 的 fetch 流覆盖「delta 拼接 → done」「SSE error 显示」「429 禁用发送」「历史 render_events 只显示 progress/observe」。
- [x] `npm run build`、`npm test` 全绿。

- [x] 取消流时给出明确提示（「已取消，本轮未落库」），不静默丢弃已收到的内容。
- [x] 历史超过 1000 条时的文案与实际保留方向一致（保留的是最早的 1000 条）。
## Answer

**新增文件**：`web/src/components/ChatTimeline.tsx`、`web/src/components/Markdown.tsx`、`web/src/components/Composer.tsx`、`web/src/App.test.tsx`（流式/错误/限流/回放四类用例）。

**时间线**：历史 `MessageItem` 按序渲染，user 用保留换行的纯文本块，assistant 走 `Markdown`；`render_events` 只取 `progress`/`observe`/`tool_call`/`tool_result`/`interrupt`，跳掉 `ready`/`session`/`done`，折进一个 `<details>` 「运行记录 N 步（显示最近 6 步）」，每行一句摘要（`run · 正在生成回复`、`repo_analyzer: …`、`→ tool`、`⏸ 等待审批：tool`）。

**Markdown**：`react-markdown` + `remark-gfm` + `rehype-highlight`；外链强制 `target=_blank rel=noopener noreferrer`；`pre` 外面包一层 `.code-block` 加语言标签；不挂 `rehype-raw`，原始 HTML 不渲染。代码高亮用一小段 `.hljs-*` 主题（浅/深各一套），不引高亮 CSS 文件。

**发送与流式**：输入框 Enter 发送、Shift+Enter 换行；发送中禁用输入并给出「取消」（`AbortController`）；请求体只带 `content` 与当前 `session_id`。`session` 事件写回会话 id 与标题，`delta` 累加到当前 assistant 气泡并即时用 Markdown 渲染，`progress`/`observe` 变成 composer 上方的状态行，`done` 落地消息（`message_id`）、清空流状态并刷新会话列表（标题与 `updated_at`）。

**错误**：`code≠0` 的信封、SSE `error`、限流 429 都进顶部 `role="alert"` 条（带 `[code] message`、可复制的 `trace_id`）；429 额外读 `Retry-After`，显示「已被限流，N 秒后可再次发送」并禁用 Composer（含 Enter），冷却结束自动恢复；配额拒绝把 `quota.scope/period/token/cost/reset_at` 拼成一行摘要。并发：`pending` 期间 Composer 整体禁用，提示「上一轮还在进行…」。

**测试（4 个）**：`delta` 拼接 → `done` 落地（并断言请求体）、SSE `error` 显示 `[500] internal server error`、429 禁用输入、`render_events` 只显示 3 步 progress/observe/tool 且不出现 `connected`。

**验证**：`npm test` 中 `src/App.test.tsx (7 tests)` 全绿；`npm run build` 通过。真实代理链路见 issue 04 的验收输出（517 个 `delta` 帧、`done` 带 usage/cost）。


## Comments
