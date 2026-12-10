# 01: 脚手架、API 客户端与 SSE 解析器

**Spec:** [P13 React 前端](../spec.md)

**What to build:** `web/` 可运行可构建可测试的最小工程，加上完整的 API 层（信封、鉴权头、SSE 解析）与单元测试。

**Blocked by:** 无

**Status:** resolved

- [x] `web/package.json`：`dev`/`build`/`preview`/`test` 脚本；依赖固定为 react 19、react-dom 19、react-markdown、remark-gfm、rehype-highlight；devDeps 为 vite 8、@vitejs/plugin-react、typescript 7、@types/react(-dom)、vitest、jsdom、@testing-library/react、jest-dom、user-event。提交 `package-lock.json`。
- [x] `tsconfig.json`/`tsconfig.node.json` 开 `strict`；`vite.config.ts` 含 `server.proxy`（`/api`、`/healthz`、`/metrics` → `http://127.0.0.1:8088`）与 vitest 配置（`environment: jsdom`、setup 文件）。
- [x] `src/api/types.ts`：照 `internal/dto` 写 `Envelope`、`SessionItem`、`SessionListData`、`MessageItem`、`MessageListData`、`SSEEvent`（含 `progress`/`interrupt`/`done`/`error` 的字段与 `usage`/`cost`/`quota`）、`ChatRequest`、`ResumeRequest`。注意 `usage`/`cost` 只出现在 `done` 与 `interrupt`，`render_events` 里也可能有 `interrupt`。
- [x] `src/api/client.ts`：`request<T>(path, init)` 解析信封（HTTP 恒 200，`code!==0` 抛带 `code`/`message`/`traceId` 的错误）、注入 `Authorization: Bearer <token>`（从注入的 token provider 读）、保留 `Retry-After`。
- [x] `src/api/stream.ts`：`openChatStream(path, body, callbacks, signal)` —— 先检查 `Content-Type`：`application/json` 时按信封解析并抛出（401/429/500），`text/event-stream` 时用 `ReadableStream` reader 按 `\n\n` 切帧、解析 `event:`/`data:`、跨 chunk 缓冲半帧；`error` 事件终止流并抛出；`ready` 心跳（`status=heartbeat`）不得触发「开始生成」回调。
- [x] 单元测试：SSE 正常多帧、一帧被拆成两个 chunk、`event:error` 终止、JSON 信封（401/429）、心跳不误触发、`data` 非 JSON 时给出可读错误。
- [x] `npm install && npm run build && npm test` 全绿。

- [x] `web/package.json` 声明 `engines.node: ">=22.22.2"`（与 README 和 jsdom 31 的下限一致）。
- [x] api 层不留无调用点的导出：`isUnauthorized`/`isRateLimited`/`isApiError` 已删，分类逻辑统一走 `describeError`。
## Answer

**新增文件**：`web/package.json`、`web/package-lock.json`、`web/tsconfig.json`、`web/vite.config.ts`、`web/index.html`、`web/src/main.tsx`、`web/src/test/setup.ts`、`web/src/test/fixtures.ts`、`web/src/api/{types,client,stream}.ts` 与两个测试文件。没有改任何 Go 代码。

**脚手架**：npm + `package-lock.json`（`npm ci` 可复现）；依赖只有 react/react-dom 19、react-markdown、remark-gfm、rehype-highlight，devDeps 为 vite 8、@vitejs/plugin-react 6、typescript 7、@types/react(-dom)、vitest 5、jsdom 31、@testing-library/{react,jest-dom,user-event}。脚本 `dev`/`build`（`tsc --noEmit && vite build`）/`preview`/`test`（`vitest run`）。`vite.config.ts` 把 `/api`、`/healthz`、`/metrics` 代理到 `http://127.0.0.1:8088`，并把 vitest 配成 jsdom + setup 文件。

**与工单的差异（1 处）**：没有拆出 `tsconfig.node.json`。`vite.config.ts` 只引用 `vite` 与插件类型，把它和 `src` 放进同一个 `strict` 程序，`npm run build` 里的单条 `tsc --noEmit` 才真的会检查到它；拆成两个文件会让这条命令漏掉配置文件，或者需要第二步 `tsc -p`，与 D8 的「`tsc --noEmit` + `vite build`」不符。`strict`、`noUnusedLocals`、`noUnusedParameters`、`verbatimModuleSyntax` 全开。

**api 层**：`types.ts` 照 `internal/dto` 写 `Envelope`/`SessionItem`/`MessageItem`/`ReplayEvent`/`StreamEvent`/`QuotaExceeded`/`ChatRequest`/`ResumeRequest`；`client.ts` 的 `request<T>` 解析信封（`code!==0` 抛 `ApiError`，带 `code`/`traceId`/`retryAfter`/`quota`）、从注入的 provider 读令牌并加 `Authorization`，`loadMessages` 循环 `offset` 直到 `has_more=false`（最多 5 页）；`stream.ts` 先看 `Content-Type`——`application/json` 时按信封抛出，`text/event-stream` 时用 `ReadableStream` 逐块解码、按空行切帧、缓冲半帧、丢弃 `ready` 心跳、把 `error` 转成异常。

**测试（15 个）**：`stream.test.ts` 覆盖多帧同 chunk、一帧跨 chunk、心跳丢弃、`error` 终止并带 quota、非 JSON 数据的可读错误、JSON 信封 401/429（含 `Retry-After`）、Bearer 注入；`client.test.ts` 覆盖 data 解包、无令牌时不带 header、`code≠0` 转 `ApiError`、401/429 分类、非 JSON 响应、分页翻完与第 5 页截断。

**验证（真实输出）**：

```
$ cd web && npm ci
added 196 packages in 3s

$ npm run build
> tsc --noEmit && vite build
✓ 477 modules transformed.
dist/index.html                   0.39 kB │ gzip:   0.27 kB
dist/assets/index-GWHiFN62.css    9.33 kB │ gzip:   2.62 kB
dist/assets/index-BFSQxiT3.js   570.79 kB │ gzip: 177.81 kB
✓ built in 253ms
# （vite 提示单 chunk > 500 kB —— react-markdown + highlight.js 的全部语法，见 issue 04 的取舍说明）

$ npm test
 ✓ src/api/client.test.ts (7 tests)
 ✓ src/api/stream.test.ts (8 tests)
 Test Files  2 passed
```


## Comments
