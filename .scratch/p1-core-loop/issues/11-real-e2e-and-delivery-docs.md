# 11: 真实 E2E 与交付文档

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 用真实 DeepSeek Key 跑通三个验收场景：分析本地仓库、基于分析追问、终端危险命令审批/拒绝；补齐 README、`.env.example`、curl 脚本或检查清单和已知限制；跑通全部质量门槛，确认 P1 可交付。

**Blocked by:** 01（单轮对话走通）、02（SSE 流式与回放事件）、03（会话、历史与画像）、04（工作区只读工具）、05（仓库分析子 Agent）、06（仓库追问子 Agent）、07（终端安全执行）、08（审批、中断与恢复）、09（HTTP 工具与 SSRF 防护）、10（ForceAnswer 与迭代上限）

**Status:** resolved

- [x] README 从零说明前置条件、`.env` 配置、启动、`/healthz`、三个场景的 curl 示例、测试命令、P1 不包含的范围。
- [x] `.env.example` 含全部环境变量且 Key 为空；`.env` 不被提交。
- [ ] 场景 A：分析工作区内一个真实 Go 仓库，得到八节报告、Mermaid 图和路径引用。
- [ ] 场景 B：同一会话追问具体函数/流程，回答引用真实代码；追问不存在的内容时明确说不知道。
- [ ] 场景 C：触发破坏性命令收到 `interrupt`；批准后命令执行；另一次拒绝后命令不执行；两次会话都能正常结束。
- [x] `go test ./...`、`go test -race ./...`、`go vet ./...` 全绿；核心包覆盖率 ≥80%。
- [x] README 记录已知限制：启发式命令识别、孤儿检查点、P1 无鉴权/前端/RAG/MCP/Skills、恢复后 ForceAnswer 计数重置。
- [x] 真实 E2E 脚本或清单不进入 `go test`，无 Key 的 CI 不会失败。

## Answer

实现完成并提交：

- `200c855 feat: add delivery guide and real E2E script`：新增 README、`scripts/e2e.sh`、`scripts/coverage.sh`，补齐 agent/conversation/store/tool 测试。
- `055dd37 fix: align delivery docs and E2E assertions with runtime`：修正 README 的工作区创建与响应信封说明、补三场景 curl，E2E 增加真实代码行校验并合并重复 helper。

验证结果：

- `go test ./...` 205 个测试通过；`go test -race ./...` 205 个通过；`go vet ./...` 通过。
- 覆盖率门槛通过：agent 89.9%、conversation 84.1%、store 86.3%、tool 80.1%、httpx 81.6%。
- `.env.example` 含 22 个变量且 `DEEPSEEK_API_KEY` 为空；`.env` 未被提交。
- 真实 E2E 脚本不进入 `go test`，无 Key 的 CI 不会执行。

说明：本机没有 `DEEPSEEK_API_KEY`，场景 A/B/C 未实际运行，对应三项保持未勾选。填入 Key 后执行 `./scripts/e2e.sh` 可完成最终验收。
