# 06: 仓库追问子 Agent

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 分析之后，用户能继续追问具体模块、函数或流程；主 Agent 把追问交给 `project_qa` 子 Agent，后者只用 search/read/scan 取证，回答引用真实文件路径，找不到证据时明确说不知道；结果直接返回；子 Agent 仍然没有终端和 HTTP 工具。

**Blocked by:** 03（会话、历史与画像）、04（工作区只读工具）

**Status:** resolved

- [x] 同一会话先完成一轮仓库分析，再追问具体模块/函数/流程；主 Agent 路由到 `project_qa`（fake 模型断言）。
- [x] `project_qa` 的回答包含真实 `path:line` 引用；对仓库中不存在的内容明确回答「没有找到证据/无法确认」，不猜测。
- [x] `project_qa` 只拥有 `project_search`、`read_files`、`project_scan`，不拥有 `terminal_exec`、`http_request`。
- [x] 追问时模型输入包含上一轮问答（最近 20 条历史）和当前项目路径。
- [x] 子 Agent 进度通过 `observe` 事件可见；最终文本直达用户。
- [x] fake 模型集成测试覆盖「有证据」与「无证据」两条路径；`go test ./...` 通过。

## Answer

实现并验证完成：

- `2e2d5fa feat: add project QA sub-agent` 注册 `project_qa`：仅持有 `project_scan`、`project_search`、`read_files`；基于真实代码取证回答，无证据时明确说明不知道；请求携带最近 20 条历史与项目路径，工具进度以 `observe` 事件推送，结果直达用户。
- 有证据与无证据两条路径由 `internal/httpx/project_qa_integration_test.go` 覆盖。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
