# 05: 仓库分析子 Agent

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 主 Agent 能把仓库分析任务交给 `repo_analyzer` 子 Agent；子 Agent 先扫描再按需搜索/读取，产出固定八节 Markdown 报告（项目概览、技术栈、目录结构、核心模块、关键流程、数据模型、Mermaid 架构图、上手建议），引用真实路径与行号；报告作为最终回答直接返回，父 Agent 不改写；子 Agent 的扫描/搜索/读取进度通过 `observe` 事件可见。

**Blocked by:** 04（工作区只读工具）

**Status:** resolved

- [x] 用户说「分析这个仓库」时，主 Agent 选择 `repo_analyzer`，不自己逐个调用只读工具（fake 模型断言路由）。
- [x] 报告包含八个固定章节：项目概览、技术栈、目录结构、核心模块、关键流程、数据模型、Mermaid 架构图、上手建议。
- [x] 报告引用真实 `path:line`；空仓库或缺少入口/构建文件时明确写「未发现」并说明不确定性，不编造。
- [x] `repo_analyzer` 只拥有 `project_scan`、`project_search`、`read_files`，不拥有 `terminal_exec`、`http_request`。
- [x] 子 Agent 的工具进度通过 `observe` 事件（agent_name/message）出现在 SSE 中。
- [x] 子 Agent 最终文本直接作为本轮 assistant 内容，主 Agent 不追加复述（ReturnDirectly 生效）。
- [x] fake 模型集成测试断言 AgentTool 调用、八节结构、路径引用、`observe` 事件和直达返回。

## Answer

实现并验证完成：

- `ec26432 feat: add repo analyzer sub-agent` 在 `internal/agent/agent.go` 与 `internal/agent/prompts.go` 注册 `repo_analyzer`：仅持有 `project_scan`、`project_search`、`read_files`；输出固定八节报告，通过 ReturnDirectly 直达用户，工具进度以 `observe` 事件推送。
- AgentTool 路由、八节结构、真实路径引用、`observe` 事件与直达返回由 `internal/httpx/subagent_integration_test.go` 覆盖。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
