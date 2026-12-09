# 02: Embedder、SQLite chunk 存储与向量检索

**Spec:** [P4 RAG](../spec.md)

**What to build:** embedding 接入、chunk 持久化、余弦检索——RAG 的向量一路。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `internal/config` 新增 `embedding` 段：`base_url`（默认 `https://api.siliconflow.cn/v1`，注释说明需 OpenAI 兼容）、`api_key`（env `EMBEDDING_API_KEY` 覆盖）、`model`（默认给出常见免费档模型名作注释示例）、`batch_size`（默认 16，>0 校验）；无 api_key 合法（降级模式）；非法 base_url 启动失败。
- [ ] `internal/store` 新增 `rag_chunks` 表与 CRUD：`StoreChunks(path根, chunks, 向量批量写入)`、`LoadChunks()`、`ChunkCount()`、按文件删除；向量存 float64 JSON 或 gob blob（选一种并在 Answer 说明理由）；同表带 `workspace_root` 哈希列以支持 D5 的启动检查。迁移进现有 `Open` 流程。
- [ ] `internal/rag` 实现 `Embedder` 封装：eino-ext `openai.NewEmbedder`（BaseURL 可配）；**embedding 缺失/调用失败返回明确 error，由上层决定降级**；批量按 `batch_size` 分批。
- [ ] 余弦检索：进程内向量暴力扫描，`Search(queryVec, topK) []RankedChunk`；维度不匹配返回明确 error（spec 验收要求不 panic、能检出）。
- [ ] 单元/集成测试：config 校验矩阵；store 往返（存→load→向量一致、重建覆盖、计数）；余弦（正交/同向/维度不匹配）；embedder 用 httptest mock OpenAI 协议（成功、批量、失败）。
- [ ] `go test ./...`、`go vet` 通过。

## Answer

待实现

## Comments
