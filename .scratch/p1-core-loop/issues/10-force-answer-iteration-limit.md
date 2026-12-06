# 10: ForceAnswer 与迭代上限

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 每个 Agent 有最大迭代次数（compose 30、repo_analyzer 20、project_qa 10，YAML 可覆盖）；达到上限前一轮时，下一次模型调用不再暴露工具，并追加系统消息要求基于已有信息直接回答；Agent 硬上限为配置值加一；正常和恢复运行都不会因超迭代直接报错，用户总能拿到收尾回答。

**Blocked by:** 04（工作区只读工具）

**Status:** ready-for-agent

- [ ] 三个 Agent 的 `max_iterations` 可被 YAML 覆盖；非正数启动失败。
- [ ] fake 模型连续请求工具直到阈值：最后一次模型调用的工具列表为空，并包含要求直接回答的系统消息。
- [ ] 最终回答以 `done` 结束，不返回 `ErrExceedMaxIterations`。
- [ ] Agent 硬上限为配置值 + 1；只有超过硬上限才报错（防御性断言）。
- [ ] 正常与 resume 运行都经过 ForceAnswer；resume 后计数器重新开始，测试记录该行为。
- [ ] 集成测试覆盖 compose 和至少一个子 Agent 的强制收尾；`go test ./...` 通过。
