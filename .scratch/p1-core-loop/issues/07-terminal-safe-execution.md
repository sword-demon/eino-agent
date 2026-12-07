# 07: 终端安全执行

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 主 Agent 能在工作区内执行 shell 命令（`sh -c`），返回退出码、耗时、合并输出；默认超时 10 秒、最大 60 秒，输出最多 8000 字符；子进程只继承 PATH/HOME/LANG/LC_ALL/TERM，不继承 API Key；工作目录必须在工作区内；破坏性命令被识别为风险并先返回拒绝结果（审批链路在 08 接入）；普通命令如 `ls`、`go test` 可执行。

**Blocked by:** 04（工作区只读工具）

**Status:** resolved

- [x] `terminal_exec` 执行 `pwd`/`ls` 返回 `exit_code=0`、合并后的 stdout/stderr 内容、`duration_ms`；工作目录为工作区内指定目录。
- [x] 命令超过配置超时被杀掉并返回超时错误；默认 10 秒、最大 60 秒，配置不能突破上限。
- [x] 输出超过 8000 字符时截断并标记 `truncated`。
- [x] 子进程环境只保留 PATH/HOME/LANG/LC_ALL/TERM；用 `env` 断言不包含 `DEEPSEEK_API_KEY` 等父进程密钥。
- [x] 工作目录在工作区外（含符号链接逃逸）返回 403 业务错误，不执行命令。
- [x] `rm -rf`、`mkfs`、`dd`、`shutdown`、`reboot`、`git reset --hard`、`git clean -fdx`、写块设备、fork bomb 等模式被识别；识别后返回「需要审批/已拒绝」的工具结果；普通命令不误判。
- [x] `tool_call`/`tool_result` 包含命令、退出码、耗时、`truncated`；结果脱敏。
- [x] 集成测试覆盖安全命令、超时、越界工作目录、破坏性拒绝；`go test ./...` 通过。

## Answer

实现并验证完成：

- `bda9c7d feat: execute terminal commands safely` 新增 `internal/tool/terminal.go`：`sh -c` 执行、退出码/耗时/合并输出、默认 10 秒超时且上限 60 秒、输出 8000 字符截断、环境变量白名单、工作目录边界校验（含符号链接逃逸）与破坏性命令识别。
- 超时、截断、环境隔离、越界、危险命令识别与脱敏由 `internal/tool/terminal_test.go`、`internal/httpx/terminal_integration_test.go` 覆盖。
- 破坏性命令的「直接拒绝」在 ticket 08 演进为挂起审批，`TestTerminalExecDestructiveRequiresApproval` 覆盖新行为。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
