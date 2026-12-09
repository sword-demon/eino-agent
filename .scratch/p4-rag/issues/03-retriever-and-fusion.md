# 03: Eino Retriever 与 RRF 融合

**Spec:** [P4 RAG](../spec.md)

**What to build:** 实现完整 `retriever.Retriever`：两路召回 + RRF 融合 + 降级。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `internal/rag` 实现 `Retriever`（满足 Eino `retriever.Retriever` 接口）：构造时注入 BM25 索引、向量搜索、Embedder（可 nil）；`Retrieve(ctx, query, opts...)` 流程：query → BM25 打分 + （有 embedder 时）query 向量余弦 → RRF（k=60，D4）合并去重（同 chunk 以最高排名计）→ 取 top_k → 映射 `[]*schema.Document`（Content=块内容，MetaData 带 `path`/`start_line`/`end_line`/`score`/`source`）。
- [ ] 降级（spec D7）：embedder 为 nil → 纯 BM25，`source=bm25`；向量维度不匹配 → Warn 日志 + 纯 BM25；检索整体失败 → 返回空结果 + Warn，不 error 出接口（工具层不崩）。
- [ ] 索引状态机：`Status()` 返回 spec 验收的 status 结构（indexed_files/chunks/has_embedding/model/dimensions/last_indexed_at）；`workspace_root` 哈希不匹配时记 Warn（D5 启动检查）。
- [ ] 存储补课（02 评审记债）：spec 第 22 行要求 chunk 表带**内容哈希**列——`rag_chunks` 表迁移加 `content_hash` 列（ticket 01 的 `Chunk.Hash` 已产出该值），重建时按哈希跳过未变化文件靠它。
- [ ] 单元测试：RRF 已知输入的精确排序断言（两路各自 top 在融合结果前列、去重正确、单路退化为该路排序）；维度不匹配降级；embedder 失败降级 + 日志断言；status 各字段。
- [ ] `go test ./internal/rag -race`、`go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
