# 05: knowledge_search 工具与 project_qa 接入

**Spec:** [P4 RAG](../spec.md)

**What to build:** 检索以工具进入子 Agent 工具集，project_qa 提示词改造。

**Blocked by:** 04

**Status:** ready-for-agent

- [ ] `internal/tool`（或 agent 装配侧）新增 `knowledge_search` 工具：入参 `query`（必填）、`top_k`（可选，默认 6）；实现走 Retriever（D6 工具化接入），返回片段数组（path/start_line/end_line/score/source）与降级说明字段；遵循现有工具的 observed/事件模式（复用 `observed` 包装与 Emitter）。
- [ ] 陈旧索引检出（02 评审记债）：向量维度与当前 embedder 不匹配时——记 Warn + **返回空结果**（spec 验收第 51 行原文），不 panic；status 的 dimensions 字段供调用方核对。
- [ ] 工具注册：`repo_analyzer` 与 `project_qa` 子 Agent 工具集加入 `knowledge_search`；`compose` 主 Agent 的 sub-agent 描述补一句「含语义检索」。
- [ ] `internal/agent/prompts.go`：`ProjectQAInstruction` 更新——优先 `knowledge_search` 获取语义相关证据、`project_search` 保留精确符号定位、引用格式不变（相对路径:行号）、检索无结果时回退 project_search 并说明。
- [ ] 集成测试：mock embedder/mock retriever 下工具返回结构与降级行为；子 Agent 可调用工具（走一次 fakeModel 的 tool_call 流）；`ProjectQAInstruction` 含关键词断言（轻量）。
- [ ] `go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
