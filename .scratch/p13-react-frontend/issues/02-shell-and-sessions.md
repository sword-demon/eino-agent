# 02: 应用外壳与会话侧栏

**Spec:** [P13 React 前端](../spec.md)

**What to build:** 两栏布局骨架 + 会话列表（分页、新建、切换、删除）+ 历史消息加载。

**Blocked by:** 01

**Status:** resolved

- [x] `App` 外壳：左栏 280px 会话列表、右栏对话区；窄屏（<900px）侧栏可折叠为顶部下拉（CSS 即可，不做路由）。
- [x] 会话列表：`GET /api/sessions?limit=20&offset=…` 渲染 `title`/`updated_at`（相对时间或本地时间）/`project_path`（空串不显示）；`has_more` 时显示「加载更多」并追加。
- [x] 新建会话：清空当前对话进入空态（不发请求；第一条消息用 `POST /api/chat/stream` 的 `session` 事件创建）。
- [x] 选择会话：加载 `GET /api/sessions/:id/messages`（循环 `offset` 直到 `has_more=false`，最多 5 页，超出显示「更早的消息未加载」）。
- [x] 删除会话：确认后 `DELETE /api/sessions/:id`，从列表移除；若删的是当前会话则回到空态。
- [x] 空态与加载态：无会话、加载中、加载失败（可重试）三种状态都有明确文案，不出现空白页。
- [x] 组件测试：列表渲染与「加载更多」、删除后移除、加载失败提示（用 mock fetch）。
- [x] 样式：CSS 变量 + 跟随 `prefers-color-scheme`；等宽字体用于时间/路径；不引入 UI 框架。

- [x] 切换 / 新建 / 删除当前会话时先中止进行中的流并复位 `pending`/`live`/`interrupt`（`stopStream`），旧流的 `delta`/`done` 不会落到新会话时间线。
## Answer

**新增文件**：`web/src/App.tsx`（外壳与状态机）、`web/src/components/SessionSidebar.tsx`、`web/src/styles.css`、`web/src/lib/format.ts`、`web/src/components/SessionSidebar.test.tsx`。

**外壳**：`App` 是两栏网格（`280px minmax(0,1fr)`），窄屏（≤900px）用一条媒体查询把侧栏变成顶部 38vh 块——纯 CSS，不引入路由；标题栏显示会话标题、`session_id` 与项目路径，右侧是令牌入口。

**侧栏**：按接口顺序（`updated_at DESC`）渲染标题、相对时间（`刚刚/分钟前/小时前/天前`，`title` 里放绝对时间）与 `project_path`（空串不显示）；`has_more` 时出现「加载更多」，点击后按 `next_offset` 追加；每行有「删除」（hover 才显示，`aria-label` 带标题）。删除先 `window.confirm`，再 `DELETE /api/sessions/:id`，成功后从列表移除；删的是当前会话就回到空态。

**历史加载**：选择会话时 `loadMessages` 翻页到 `has_more=false`（每页 200、最多 5 页），超出时在时间线顶部显示「更早的消息未加载（只保留了最近 1000 条）」；三种状态都有文案——「正在加载会话…」「还没有会话，发一条消息开始。」「加载失败 + 重试」。

**样式**：CSS 变量 + `prefers-color-scheme`（深色是截图里的默认外观），等宽字体只用于时间/路径/tag，单一强调色 `--accent`（深青）；没有渐变、玻璃拟态或卡片堆叠，分隔用 1px 边框与留白。

**测试（5 个）**：列表渲染与空项目路径隐藏、加载更多只在点击时触发、选择与删除回调参数、失败提示与重试、空态文案。

**验证**：`npm test` 中 `src/components/SessionSidebar.test.tsx (5 tests)` 全绿。


## Comments
