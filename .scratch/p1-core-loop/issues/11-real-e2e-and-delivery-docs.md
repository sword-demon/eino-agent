# 11: 真实 E2E 与交付文档

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 用真实 DeepSeek Key 跑通三个验收场景：分析本地仓库、基于分析追问、终端危险命令审批/拒绝；补齐 README、`.env.example`、curl 脚本或检查清单和已知限制；跑通全部质量门槛，确认 P1 可交付。

**Blocked by:** 01（单轮对话走通）、02（SSE 流式与回放事件）、03（会话、历史与画像）、04（工作区只读工具）、05（仓库分析子 Agent）、06（仓库追问子 Agent）、07（终端安全执行）、08（审批、中断与恢复）、09（HTTP 工具与 SSRF 防护）、10（ForceAnswer 与迭代上限）

**Status:** ready-for-agent

- [ ] README 从零说明前置条件、`.env` 配置、启动、`/healthz`、三个场景的 curl 示例、测试命令、P1 不包含的范围。
- [ ] `.env.example` 含全部环境变量且 Key 为空；`.env` 不被提交。
- [ ] 场景 A：分析工作区内一个真实 Go 仓库，得到八节报告、Mermaid 图和路径引用。
- [ ] 场景 B：同一会话追问具体函数/流程，回答引用真实代码；追问不存在的内容时明确说不知道。
- [ ] 场景 C：触发破坏性命令收到 `interrupt`；批准后命令执行；另一次拒绝后命令不执行；两次会话都能正常结束。
- [ ] `go test ./...`、`go test -race ./...`、`go vet ./...` 全绿；核心包覆盖率 ≥80%。
- [ ] README 记录已知限制：启发式命令识别、孤儿检查点、P1 无鉴权/前端/RAG/MCP/Skills、恢复后 ForceAnswer 计数重置。
- [ ] 真实 E2E 脚本或清单不进入 `go test`，无 Key 的 CI 不会失败。
