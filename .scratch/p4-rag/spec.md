# P4 RAG：仓库混合检索与检索增强问答

Status: resolved

## Problem Statement

P1 的 `project_qa` 依赖 `project_search`（字面量匹配）+ `read_files` 定位证据：问「错误处理模式是什么样」这类**语义**问题时，字面量搜索找不到「err != nil」「return fmt.Errorf」以外的线索，模型只能靠通用知识泛泛而谈，或反复读文件浪费时间。原项目清单里 RAG（embedding、BM25/RRF）正是为这个能力缺口准备的。README 把 RAG 列为 P1 不包含，现在补上。

要解决三件具体的事：

1. **索引**：把工作区仓库的代码与 Markdown 切成块，向量化后持久化；仓库文件变化时能重建，不让索引悄悄变陈旧。
2. **检索**：给定自然语言问题，混合 BM25（关键词）与向量（语义）两路召回，RRF 融合排序，返回带真实文件路径与行号的片段。
3. **接入**：`project_qa` 在回答前能拿到检索结果作为优先证据源；检索能力对主 Agent 也可用。

验收仍只要求后端；沿用 P1 加固决策——**不引入需要 docker-compose 的外部中间件**（Milvus 等向量库不在本期），检索规模是「一个仓库的代码块」（千级），暴力扫描足够。

## Solution

新增 `internal/rag` 深模块，按 Eino 组件接口族实现（这是本期的学习重点）：

- **Embedder**：`embedding.Embedder` 接口（`EmbedStrings(ctx, texts) ([][]float64, error)`）。OpenAI 兼容实现来自 `eino-ext/components/embedding/openai`（BaseURL 可指向任意 OpenAI 兼容供应商）。向量存储：**进程内 + SQLite 持久化**（向量存 blob，启动时全量加载进内存——千级条目 × 1024 维 float64 ≈ 数 MB，暴力余弦毫秒级）。
- **Indexer**：`indexer.Indexer` 接口（`Store(ctx, docs) (ids, error)`），SQLite 表存 chunk（路径、起止行、内容、向量 blob、内容哈希）。重建时按哈希跳过未变化文件，全量重建也要在秒级完成。
- **Retriever**：`retriever.Retriever` 接口（`Retrieve(ctx, query, opts) ([]*schema.Document, error)`）。两路召回：BM25 用纯 Go 进程内实现（不依赖 SQLite FTS5，避免 cgo；千级文档内存打分足够），向量用余弦相似度；RRF（Reciprocal Rank Fusion, k=60）融合。
- **分块（chunking）**：纯 Go 实现，不引入额外依赖——按行窗口切（默认 ~60 行，重叠 ~10 行），函数/结构块边界对齐可后优化；文件级元数据（路径、语言）挂在 `schema.Document.MetaData`。

接入方式：`knowledge_search` 工具（注册给两个子 Agent），内部调 Retriever；`project_qa` 提示词更新为「优先用 knowledge_search 获取语义相关的证据，project_search 保留做精确符号定位」。主 Agent 的 sub-agent 描述同步更新。

## User Stories

1. 作为代码学习者，我希望用自然语言问「这个项目怎么处理错误」，检索返回散落在多个文件里的相关代码块，以便追问有据可依。
2. 作为代码学习者，我希望索引持久化在 SQLite，重启服务后不用重新 embedding 就能继续检索。
3. 作为代码学习者，我希望仓库文件变化后能重建索引，只重新处理变化的文件，以便索引不陈旧、开销可控。
4. 作为代码学习者，我希望看到每个检索结果的真实路径与行号，以便像 project_search 一样可直接引用。
5. 作为代码学习者，我希望 embedding 供应商不可用时检索自动退化为纯 BM25，以便问答能力不整体失效。

## Decisions

- **D1 向量库 = SQLite + 进程内存**：千级 chunk 规模下暴力余弦 + 内存索引足够（ADR-0004 记录）；引入 Milvus 属过早优化，等 chunk 到 10 万级或需要多副本共享再议。
- **D2 Embedding 供应商可插拔**：`embedding.base_url`/`embedding.api_key`/`embedding.model` 三项配置，默认 OpenAI 兼容协议。DeepSeek 本身无 embedding API，用户需自备兼容供应商（siliconflow/dashscope/OpenAI 等）；**无 embedding 配置时 RAG 降级为纯 BM25**（显式可用的降级，不是静默失败）。
- **D3 BM25 纯 Go 进程内实现**：不引 cgo/SQLite FTS5；`blevesearch` 等第三方库也不引——BM25 打分核心 ~100 行，自实现可控且是学习内容。
- **D4 RRF 融合，不做加权调参**：两路各自排序后 RRF（k=60）合并，不引入可调权重旋钮（YAGNI；有真实 badcase 再考虑 weighted RRF）。
- **D5 索引生命周期 = 手动触发 + 启动检查**：`POST /api/rag/index` 触发（重新）索引，响应含每文件哈希命中/缺失统计；服务启动时若发现索引指向的工作区根与当前不符（路径哈希不匹配）记 Warn 提示重建。不做文件 watcher。
- **D6 工具化接入，不改造 agent 编排**：检索以 `knowledge_search` 工具进入子 Agent 工具集，`project_qa` 提示词引导优先使用。不把 retriever 编进 graph 节点——当前 ADK 闭环以工具为核心，graph 编排留到有真实组合需求时。
- **D7 检索失败不影响问答**：embedding 调用失败、索引为空、SQLite 损坏都降级为「无检索结果」+ 日志，`project_qa` 继续走 project_search 路径——复用 P2/P3 的「可观测性/配额故障不影响对话」原则。

## Acceptance

- [x] `embedding` 配置段：`base_url`、`api_key`、`model`、`batch_size`；无 api_key 时启动成功但 RAG 降级为纯 BM25 并记 Info 日志；非法 URL 启动失败。
- [x] 索引：`POST /api/rag/index`（body 可选 `path`，默认工作区根）返回 `{files, chunks, skipped, duration_ms}`；重建幂等（连续两次，第二次全部 skipped）；只读 workspace 内路径，越界 400。
- [x] `GET /api/rag/status`：`{indexed_files, chunks, has_embedding, model, dimensions, last_indexed_at}`。
- [x] 检索：`knowledge_search` 工具（query 必填、`top_k` 可选默认 6）；返回片段带 `path`、`start_line`、`end_line`、`score`、来源标记（`bm25`/`vector`/`fused`）；向量维度不匹配的旧索引能被检出并提示重建（记 Warn，向量路返回空、BM25 照常返回，不 panic——裁决见 ADR-0004）。
- [x] 混合检索质量：BM25 单路（无 embedding 配置）对关键词查询返回相关块；有 embedding 时语义查询（同义改写）能召回字面量搜索找不到的块；RRF 融合结果包含两路 top 结果。
- [x] `project_qa` 提示词更新且 e2e 中检索结果被引用（回答含检索命中的真实路径）。
- [x] 降级：无 embedding 配置时全链路可用（索引跳过向量化、检索纯 BM25、e2e 断言检索仍返回结果）；embedding API 故障时检索降级为纯 BM25 + Warn 日志。
- [x] `go test ./...`、`go test -race ./internal/rag`、`go vet` 通过；`internal/rag` 覆盖率 ≥80%。
- [x] e2e（真实 Key）：真实供应商 embedding 索引 demo 仓库 → 语义查询返回带路径行号的结果 → `/api/rag/status` 一致 → `project_qa` 回答引用检索路径。
- [x] README「P1 不包含」移除 RAG；GLOSSARY 补 Chunk/Embedding/RRF 词条；ADR-0004 记录 D1/D3/D5/D6。

## Out of Scope

- Milvus 等向量数据库与 ANN 索引（D1）
- weighted RRF / 重排序模型（rerank）（D4）
- 文件 watcher 自动重建（D5）
- retriever 进 graph 编排（D6）
- Markdown/代码 AST 级智能分块（按行窗口 + 重叠即可）
- 多仓库多索引域（单工作区根单索引）
