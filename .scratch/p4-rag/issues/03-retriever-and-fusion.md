# 03: Eino Retriever 与 RRF 融合

**Spec:** [P4 RAG](../spec.md)

**What to build:** 实现完整 `retriever.Retriever`：两路召回 + RRF 融合 + 降级。

**Blocked by:** 02

**Status:** resolved

- [x] `internal/rag` 实现 `Retriever`（满足 Eino `retriever.Retriever` 接口）：构造时注入 BM25 索引、向量搜索、Embedder（可 nil）；`Retrieve(ctx, query, opts...)` 流程：query → BM25 打分 + （有 embedder 时）query 向量余弦 → RRF（k=60，D4）合并去重（同 chunk 以最高排名计）→ 取 top_k → 映射 `[]*schema.Document`（Content=块内容，MetaData 带 `path`/`start_line`/`end_line`/`score`/`source`）。
- [x] 降级（spec D7）：embedder 为 nil → 纯 BM25，`source=bm25`；向量维度不匹配 → Warn 日志 + 纯 BM25；检索整体失败 → 返回空结果 + Warn，不 error 出接口（工具层不崩）。
- [x] 索引状态机：`Status()` 返回 spec 验收的 status 结构（indexed_files/chunks/has_embedding/model/dimensions/last_indexed_at）。
- [ ] `workspace_root` 哈希不匹配时记 Warn（D5 启动检查）——**推迟到 ticket 04**：retriever 不持有 workspace 根路径，启动检查属于索引管线的职责（04 装配时对比 store 里的 root_hash 与当前工作区哈希）。
- [x] 存储补课（02 评审记债）：spec 第 22 行要求 chunk 表带**内容哈希**列——`rag_chunks` 表迁移加 `content_hash` 列（ticket 01 的 `Chunk.Hash` 已产出该值），重建时按哈希跳过未变化文件靠它。
- [x] 单元测试：RRF 已知输入的精确排序断言（两路各自 top 在融合结果前列、去重正确、单路退化为该路排序）；维度不匹配降级；embedder 失败降级 + 日志断言；status 各字段。
- [x] `go test ./internal/rag -race`、`go test ./...`、`go vet` 通过。

## Answer

实现并验证完成：

- **Retriever（`retriever.go`）**：满足 Eino `retriever.Retriever` 接口（`var _` 断言）。构造 `NewRetriever(RetrieverOptions)`：BM25 必填（nil 时构造报错，快速失败），Vector/Embedder 可 nil；`Chunks map[string]IndexedChunk` 由装配方从 store 加载后注入——**rag 包不依赖 store 包**（`IndexedChunk` 是检索视角的纯数据结构，与 store 的 `StoredRAGChunk` 字段一致，装配层复制即可），保持检索与持久化解耦。
- **Retrieve 流程**：`GetCommonOptions` 取 `TopK`（默认 6 = `defaultTopK`，与 ticket 05 的工具默认一致）→ BM25 `Search(query, topK)` → 有 embedder 时 `vectorHits`：`EmbedStrings([query])` → 维度与 `VectorIndex.Dimensions()` 比对 → 余弦 `Search` → `fuseRRF(bm25Hits, vecHits, k=60, topK)` → 按 chunk ID 映射 `[]*schema.Document`。MetaData：`path`/`start_line`/`end_line`/`score`（RRF 融合分）/`source`（`bm25`/`vector`/`fused`，按两路命中情况标记）。
- **RRF（D4）**：`fuseRRF` 每路贡献 `1/(k+rank+1)`，同 chunk 双路命中分数相加（去重自动完成——map 合并）；k=60 规范值，无权重旋钮。测试精确断言：`a=1/1+1/3, b=1/2+1/1 → b>a` 排序、双命中分数 > 单命中、单路退化为该路原始顺序。
- **降级（D7）**：embedder 为 nil → 纯 BM25（`source=bm25`）；embedding 调用失败 → Warn 日志 + 空 vectorHits（BM25 路照跑）；维度不匹配 → Warn（含 query_dim/index_dim）+ 空 vectorHits；`Retrieve` 本身除空 BM25 构造外**不返回 error**——工具层不崩。
- **Status()**：`IndexStatus{IndexedFiles, Chunks, HasEmbedding, Model, Dimensions, LastIndexedAt}`，字段值由装配方在构造时注入（含 `LastIndexedAt`，评审后补上注入通道；ticket 04 的索引管线负责刷新），retriever 只读快照。`LastIndexedAt` 空 = 从未索引。**D5 启动检查不在本票**：retriever 不持有 workspace 根路径，该检查归属索引管线，已移入 ticket 04 工单（原答案误勾，已修正）。
- **存储补课**：`rag_chunks` 表加 `content_hash` 列（`RAGChunk.ContentHash`，`RAGChunkInput` 同步），`StoredRAGChunks` 返回该值；glebarez/sqlite 的 AutoMigrate 对已有表执行 ALTER TABLE ADD COLUMN，无需手写迁移 SQL；测试断言 hash 往返。
- **插入排序去重（01/02 评审记债收口）**：三处同形 topK 截断（BM25 Search、VectorIndex Search、fuseRRF）提取为 `topk.go` 的泛型 `topKCapped[T scored]`，三个类型实现 `getID/getScore`。
- **评审修复**：构造校验「Embedder 非 nil 但 Vector 为 nil」组合（原实现会在 Retrieve 时 nil 解引用 panic，违反 D7 不崩）；降级日志断言测试（`TestRetrieverDegradeLogsWarning`，slog TextHandler + bytes.Buffer）；source/元数据键提为具名常量（`sourceBM25` 等、`metaPath` 等，对齐 telemetry 的 labelScope 风格）；fuseRRF 同形循环合并。
- 测试 17 例新增：RRF 精确排序/去重/单路、Eino 接口断言、构造校验（含 embedder-without-vector 拒绝）、混合检索元数据、三种降级（无 embedder/维度不匹配/embedder 失败）+ 降级日志断言、空 query、默认 topK、Status 字段（含 LastIndexedAt 注入）。
- 验证：`go test ./...` 582 passed / 11 packages、`go test -race ./internal/rag` 33 passed、`go vet` 干净、`internal/rag` 覆盖率 ≥80%。

## Comments
