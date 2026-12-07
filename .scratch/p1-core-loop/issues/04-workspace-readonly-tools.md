# 04: 工作区只读工具

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 主 Agent 获得三个只读工具：扫描目录、搜索关键词、读取文件；所有路径被限制在工作区根内（含符号链接逃逸），扫描跳过依赖/构建目录，搜索和读取有数量/长度上限，输出中的密钥被脱敏；工具调用和结果通过 SSE 的 `tool_call`/`tool_result` 事件可见；Agent 能基于真实代码回答一个简单问题。

**Blocked by:** 02（SSE 流式与回放事件）

**Status:** resolved

- [x] `project_scan` 返回树状文本和统计；默认深度 8、最多 350 条，超限标记 `truncated`；跳过 `.git`、`node_modules`、`vendor`、`data`、`dist`、`build`、`target`。
- [x] `project_search` 大小写不敏感、不解释正则；默认最多 80 条、单行 260 字符；跳过超过 512KB 的文件；输出 `路径:行号: 内容`；结果脱敏。
- [x] `read_files` 每次最多 10 个文件、单文件最多 5000 字符；支持 `start_line`/`end_line`；返回 `truncated` 与 `next_start_line`；含 NUL 的二进制文件被拒绝；内容脱敏。
- [x] 扫描/读取工作区外路径（含 `..` 与符号链接逃逸）返回 403 业务错误，不读取文件。
- [x] 工具执行前后分别发送 `tool_call`（call_id/name/arguments）与 `tool_result`（call_id/name/result/error/duration_ms/truncated）。
- [x] 工作区放置含假密钥的文件，`read_files` 结果、模型输入和 SSE 中都不出现明文。
- [x] 主 Agent 在 fake 模型驱动下完成「先 scan、再 read、再回答」的集成测试；`go test ./...` 通过。

## Answer

实现并验证完成：

- `40dfe49 feat: add workspace read-only tools` 新增 `internal/tool/workspace.go`（scan/search/read_files）、`internal/tool/path.go`（工作区边界与符号链接逃逸校验）、`internal/tool/redact.go`（密钥脱敏）与 `internal/tool/tools.go`（`tool_call`/`tool_result` 事件包装）。
- 越界路径（含 `..` 与符号链接）返回 403 且不读取文件；工具结果、模型输入与 SSE 均脱敏；扫描跳过依赖/构建目录，搜索与读取有数量/长度上限。覆盖于 `internal/tool/workspace_test.go`、`internal/tool/path_test.go`、`internal/tool/redact_test.go`、`internal/tool/tools_test.go` 与 `internal/httpx/tools_integration_test.go`。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
