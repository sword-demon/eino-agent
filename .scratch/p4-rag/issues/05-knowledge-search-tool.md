# 05: knowledge_search 工具与 project_qa 接入

**Spec:** [P4 RAG](../spec.md)

**What to build:** 检索以工具进入子 Agent 工具集，project_qa 提示词改造。

**Blocked by:** 04

**Status:** resolved

- [x] `internal/tool`（或 agent 装配侧）新增 `knowledge_search` 工具：入参 `query`（必填）、`top_k`（可选，默认 6）；实现走 Retriever（D6 工具化接入），返回片段数组（path/start_line/end_line/score/source）与降级说明字段；遵循现有工具的 observed/事件模式（复用 `observed` 包装与 Emitter）。
- [x] 陈旧索引检出（02 评审记债）：向量维度与当前 embedder 不匹配时——记 Warn + **向量路返回空、BM25 照常**（spec 验收文字已在 06 票按 D7 裁决修订，见 ADR-0004），不 panic；status 的 dimensions 字段供调用方核对。
- [x] 工具注册：`repo_analyzer` 与 `project_qa` 子 Agent 工具集加入 `knowledge_search`；`compose` 主 Agent 的 sub-agent 描述补一句「含语义检索」。
- [x] `internal/agent/prompts.go`：`ProjectQAInstruction` 更新——优先 `knowledge_search` 获取语义相关证据、`project_search` 保留精确符号定位、引用格式不变（相对路径:行号）、检索无结果时回退 project_search 并说明。
- [x] 集成测试：mock embedder/mock retriever 下工具返回结构与降级行为；子 Agent 可调用工具（走一次 fakeModel 的 tool_call 流）；`ProjectQAInstruction` 含关键词断言（轻量）。
- [x] `go test ./...`、`go vet` 通过。

## Answer

实现并验证完成：

- **knowledge_search 工具（`internal/tool/knowledge.go`）**：`NewKnowledgeSearchTool(KnowledgeRetriever)`——窄接口只声明 `Retrieve`，tool 包不依赖 rag 包（`rag.Retriever` 天然满足接口，鸭子类型直连）。入参 `query`（必填，blank 400 code 信封）、`top_k`（默认 6、上限 20，clamp 后传 `retriever.WithTopK`）。返回 `{results: [{path, start_line, end_line, score, source, content}], note?}`；**降级 note 字段**：检索失败（「检索暂时不可用…可改用 project_search」）与空结果（「语义检索无结果…」）各自给模型可读的回退指引——工具不返回 error（D7）。schema 用仓库惯例的 `utils.InferTool` + jsonschema tag（评审前曾手写 ToolInfo，回归惯例）。**observed 包装复用**：`observed{InvokableTool, name: "knowledge_search"}` 照搬现有三工具的模式，tool_call/tool_result 事件与 DurationMS 全部自动带上。
- **陈旧索引检出**：`VectorIndex.Search` 跳过维度不符条目（03 已实现），本票补 `TestVectorSearchSkipsStaleDimensionDocs` 钉住行为（stale 4 维文档不 panic、被跳过，`Dimensions()` 供 status 核对）；Retriever 层的维度 Warn + 纯 BM25 降级在 03 的 `vectorHits` 已覆盖并有日志断言。
- **注册（`cmd/server/main.go`）**：`ragPipeline` 三个访问器（BM25Index/VectorIndex/Chunks，04 评审预留）装配 `rag.Retriever` → `tool.NewKnowledgeSearchTool(ragRetriever)`；`subAgentTools = append(workspaceTools, knowledgeSearch)` 同时注入 repo_analyzer 与 project_qa；两个子 Agent 的 Description 补「（工具含语义检索 knowledge_search）」——compose 主 Agent 靠描述路由。
- **提示词（`internal/agent/prompts.go`）**：`ProjectQAInstruction` 改为「优先 knowledge_search（自然语言问题）→ 拿不到再 project_search（字面量精确符号）→ read_files 确认上下文」；引用格式 `相对路径:行号` 不变；新增「knowledge_search 返回空或提示不可用时回退 project_search 并说明」条目。`RepoAnalyzerInstruction` 不动（票面只要求 project_qa 改造）。
- **集成测试**：`internal/tool/knowledge_test.go` 6 例（返回结构含全部五字段、校验矩阵含 bad json 走框架 500 信封、空结果降级 note、retriever 失败降级不 error、topK clamp 断言捕获值）；`internal/httpx/knowledge_search_integration_test.go` 2 例（**子 Agent tool_call 全链路**：scriptedModel 派 project_qa 调 knowledge_search，断言 SSE tool_call/tool_result 事件 + 模型收到 tool result + 结果含 path；`ProjectQAInstruction` 四关键词断言）。
- 测试修正过程：初版断言「bad json 返回 400」与「结果条数 ≤ topK」都不符合实际——bad JSON 被 Eino 框架层拦下（observed 转成 500 信封，工具函数不执行）；topK 截断是 retriever 内部职责（fake 返回全量时工具如实透传），改为断言传给 retriever 的 topK 已 clamp。
- 验证：`go test ./...` 604 passed / 11 packages、`go vet` 干净、gofmt 无差异。

## Comments
