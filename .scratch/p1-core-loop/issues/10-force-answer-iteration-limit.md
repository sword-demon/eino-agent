# 10: ForceAnswer 与迭代上限

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 每个 Agent 有最大迭代次数（compose 30、repo_analyzer 20、project_qa 10，YAML 可覆盖）；达到上限前一轮时，下一次模型调用不再暴露工具，并追加系统消息要求基于已有信息直接回答；Agent 硬上限为配置值加一；正常和恢复运行都不会因超迭代直接报错，用户总能拿到收尾回答。

**Blocked by:** 04（工作区只读工具）

**Status:** resolved

- [x] 三个 Agent 的 `max_iterations` 可被 YAML 覆盖；非正数启动失败。
- [x] fake 模型连续请求工具直到阈值：最后一次模型调用的工具列表为空，并包含要求直接回答的系统消息。
- [x] 最终回答以 `done` 结束，不返回 `ErrExceedMaxIterations`。
- [x] Agent 硬上限为配置值 + 1；只有超过硬上限才报错（防御性断言）。
- [x] 正常与 resume 运行都经过 ForceAnswer；resume 后计数器重新开始，测试记录该行为。
- [x] 集成测试覆盖 compose 和至少一个子 Agent 的强制收尾；`go test ./...` 通过。

## Answer

`internal/agent/force_answer.go` 每轮 run 统计工具调用轮次，达到 `max_iterations-1` 后清空 `ToolInfos` 并只追加一次要求直接回答的系统消息；中间件同时执行 `max_iterations+1` 的硬上限。ADK 会把 `RemainingIterations` 持久化进 checkpoint，因此 ADK 自身计数器不再承担上限（`adkIterationCeiling`），否则晚中断的 resume 会在 ForceAnswer 触发前报错。

集成测试覆盖 compose、`repo_analyzer`、硬上限与 resume（含晚中断回归）；`internal/config/config_test.go` 覆盖 YAML 覆盖与非正数校验。`go vet ./...`、`go test ./...`（163 个测试）通过。

提交：`14804fb feat: force a direct answer before iteration limit`、`0d8ae83 fix: keep force answer working after a late resume`。
