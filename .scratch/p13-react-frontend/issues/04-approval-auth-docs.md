# 04: 审批、令牌与文档/CI

**Spec:** [P13 React 前端](../spec.md)

**What to build:** 审批弹窗与 resume 流、401 令牌输入，以及 README/GLOSSARY/ADR/CI 同步。

**Blocked by:** 03

**Status:** resolved

- [x] 审批弹窗：收到 `interrupt` 时显示 `tool_name`、`arguments`（尝试 JSON 美化，失败原样）、`reason`、可选备注；approve/reject 两个按钮，提交后禁用，调用 `POST /api/chat/resume`（`session_id`/`approval_id`/`decision`/`comment`）并继续消费 SSE 流。
- [x] 恢复后：`done` 落地新的 assistant 消息；拒绝时展示后续回答（后端仍以 `done` 结束）；resume 失败（400/403）给出可读提示且不重复提交。
- [x] 刷新场景：说明中断态不会跨刷新保留（`approval_id` 只在流里），界面在流结束但无 `done` 时给出「若这里停在审批，请重新发起」的提示。
- [x] 令牌：401 时弹令牌输入框（可取消，取消即停在错误态）；令牌存 `localStorage`，提供「清除令牌」；请求统一带 `Authorization: Bearer`，清空后不带。
- [x] 测试：审批 approve/reject 调用参数正确、提交中禁用、resume 失败提示、401 → 输入令牌后重试成功。
- [x] README：前置条件补 Node 22.22+ 与 npm；快速开始补 `cd web && npm ci && npm run dev`（说明 Vite 5173 代理到 8088）；新增小节说明界面能力与限制；`## 测试与质量门槛` 补前端命令与 CI 的 web job；`## 已知限制` 补「仅 dev server / 无 Mermaid / 刷新丢失待审批 / 断线不重连 / 同会话串行」；`## P1 不包含` 把前端改为部分落地（Mermaid 未做，其余保留）；`## 目录` 补 `web/`。
- [x] `GLOSSARY.md`：新增 `### Frontend` 小节，至少「会话侧栏（Session Sidebar）」「流式视图（Streaming View）」「审批弹窗（Approval Dialog）」三条（三行格式 + `_Avoid_`）。
- [x] `docs/adr/0013-react-frontend-mvp.md`：14–22 行，`## Considered Options`（D1–D8）+ `## Consequences`，README 前端小节引用它。
- [x] `.gitignore`：补 `web/node_modules`、`web/dist`、`*.local`（若选全局 `node_modules/` 需说明）。`.dockerignore`：补 `web/node_modules`（产物若将来进镜像再从 `.dockerignore` 调整）。
- [x] `.github/workflows/ci.yml` 增加 `web` job：`actions/setup-node@v4`（`node-version: 22`、`cache: npm`、`cache-dependency-path: web/package-lock.json`）、`npm ci`、`npm run build`、`npm test -- --run`、`timeout-minutes: 15`；`actionlint` 无告警。
- [x] `spec.md` 的 Acceptance 全部勾选后把 `Status:` 改为 `resolved`。
- [x] 验证并贴输出：`npm run build`、`npm test`、`npm run dev` 起服务后 `curl -s localhost:5173/`（HTML）与 `curl -s localhost:5173/healthz`（经代理返回 `{"status":"ok"}`，需同时起 Go 服务）；Go 侧门槛（`go test ./...`、`./scripts/coverage.sh`）不受影响。

- [x] `.dockerignore` 同时排除 `web/dist`（镜像不 COPY `web/`，只是别让构建产物污染上下文）。
## Answer

**新增文件**：`web/src/components/ApprovalDialog.tsx`、`web/src/components/TokenDialog.tsx`，以及 `.github/workflows/ci.yml` 的 `web` job、`.gitignore`/`.dockerignore`、`README.md`、`GLOSSARY.md`、`docs/adr/0013-react-frontend-mvp.md`。没有改任何 Go 代码。

**审批**：收到 `interrupt` 时打开对话框，展示 `tool_name`、`reason` 与格式化后的 `arguments`（`JSON.stringify(..., 2)`，解析失败原样显示），可填 ≤500 字备注；「批准执行」「拒绝」都把 `{session_id, approval_id, decision, comment?}` POST 到 `/api/chat/resume` 并在同一条流里继续消费。提交中两个按钮禁用；**resume 失败（400/403）后对话框锁定**——决策按钮换成「关闭」并提示「同一个 approval 只能 resume 一次」，避免重复提交。拒绝时后端仍以 `done` 结束，后续回答照常显示。

**令牌**：任何 401 都会弹令牌输入框，保存后**立即**把 provider 换成新令牌并重试同一动作（`saveToken` 里同步 `setTokenProvider`，不等 effect）；令牌存 `localStorage` 的 `eino-agent.token`，标题栏有「已带令牌 · 清除」，清空后请求不再带 `Authorization`。取消即停在未认证错误态。

**刷新场景**：中断态不跨刷新保留，流结束却既无 `done` 也无 `interrupt` 时给出提示「这一轮流没有正常结束…若这里停在审批，请重新发起」。

**文档与 CI**：README 前置条件加 Node 22.22+、快速开始加 `### 用前端界面`（启动命令、能力与边界）、`## 测试与质量门槛` 加 `npm run build`/`npm test`、CI 段落补 `web` job、`## 已知限制` 加两前端条目（仅 dev server / 不渲染 Mermaid / 刷新丢审批 / 断线不重连 / 同会话串行）、`## P1 不包含` 改为前端 MVP 已落地且 Mermaid 未做、`## 目录` 加 `web/`。`GLOSSARY.md` 新增 `### Frontend` 三条词条。ADR-0013 共 20 行（D1–D8 + Consequences），README 前端小节引用它。`ci.yml` 的 `web` job：`actions/setup-node@v4`（`node-version: 22`、`cache: npm`、`cache-dependency-path: web/package-lock.json`）、`npm ci`、`npm run build`、`npm test -- --run`、`timeout-minutes: 15`，与三个 Go job 并行。

**端到端验收（真实输出）**：

```
$ cd web && npm run dev      # 后台，http://localhost:5173
$ curl -s localhost:5173/ | head -3
<!doctype html>
<html lang="zh-CN">
  <head>

$ curl -s localhost:5173/healthz          # 经 Vite 代理到 8088
{"status":"ok"}

# 经代理的真实流式请求（3 秒时已有 42 行，说明代理不缓冲）
$ curl -sN localhost:5173/api/chat/stream -H 'Content-Type: application/json'     -d '{"content":"用一句话介绍这个服务"}' > /tmp/p13-stream.sse
3 秒时已收到 42 行
event: ready
data: {"type":"ready","status":"connected"}

event: session
data: {"type":"session","session_id":"33cbbd58-86a6-4427-a814-823ce906b659","title":"用一句话介绍这个服务"}

event: progress
data: {"type":"progress","stage":"prepare","session_id":"…","content":"已加载会话上下文","message":"已加载会话上下文"}
…
# 共 1584 行、517 个 delta 帧，结尾：
event: done
data: {"type":"done","session_id":"…","message_id":"4180f577-…","usage":{"prompt_tokens":5197,"cached_tokens":4480,"completion_tokens":941,"total_tokens":6138},"cost":{"amount_micros":0,"currency":"CNY","unpriced":true}}
```

**浏览器实测**（agent-browser 0.43.0 + Chrome for Testing，截图在 `assets/`）：

- `01-empty.png` — 空态与侧栏（深色，系统 `prefers-color-scheme: dark`）。
- `02-streaming.png` — 打开历史会话后 Markdown 渲染：标题、列表、`mermaid` 代码块（按普通代码显示，符合「不渲染 Mermaid」）、中文 `路径:行号` 引用；页面里还有 `<details>运行记录 8 步（显示最近 6 步）</details>`。
- `03-approval.png` — 审批弹窗：工具 `terminal_exec`、原因 `rm -rf`、参数 `{"command": "rm -rf marker.txt"}`、备注框、拒绝/批准执行。
- `04-resumed.png` — 批准后对话框关闭，恢复流以 `done` 结束并渲染新回答；`workspace/marker.txt` 已被删除（真实工具执行）。
- 另外在浏览器里发了一轮普通对话（`用两句话说明你能做什么`），用户消息与助手回答都正常出现在时间线里。

**其他验证**：

```
$ npm run build   # tsc --noEmit && vite build
✓ built in 253ms

$ npm test
 ✓ src/api/client.test.ts (7)  ✓ src/api/stream.test.ts (8)
 ✓ src/components/SessionSidebar.test.tsx (5)  ✓ src/App.test.tsx (7)
 Tests  27 passed (27)

$ docker run --rm -v "$PWD":/repo -w /repo rhysd/actionlint:latest .github/workflows/ci.yml .github/workflows/e2e.yml
（无输出，exit 0）

$ go build ./... && go vet ./... && go test ./... -count=1 && ./scripts/coverage.sh
build/vet 干净；16 个包全 ok；coverage gate passed: all core packages >= 80%
```

**验证时发现的既有缺陷（Go 侧，非 P13，未修）**：用仓库 `config.yaml` 的默认相对路径起服务会失败：

```
$ go run ./cmd/server
{"level":"ERROR","msg":"server exited","error":"build db report tools: report: open "./data/agent.db": SQL logic error: out of memory (1)"}
$ SQLITE_PATH="$PWD/data/agent.db" go run ./cmd/server     # 绝对路径正常启动
$ SQLITE_PATH=./data/fresh-probe.db go run ./cmd/server    # 全新的相对路径同样失败
```

已在 `git worktree` 的 HEAD（aa6ac65）复现，与 P10–P13 无关；`internal/report.openReadOnly` 用 `url.URL{Scheme:"file", Path: 原样相对路径}` 拼 DSN，这个驱动下相对路径会返回 `SQLITE_NOMEM`。本次验收用绝对 `SQLITE_PATH` 起服务（同一条代码路径、同一 DB），未改任何 Go 代码——修复建议（`filepath.Abs` 后再拼 URI）留给独立工单。

**取舍说明**：`vite build` 提示单 chunk 570 kB（gzip 178 kB），来自 react-markdown + highlight.js 的全量语法。MVP 只跑 dev server、不做生产部署，故没有做按需语言注册或代码分割。

## Comments
