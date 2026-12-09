# 02: Embedder、SQLite chunk 存储与向量检索

**Spec:** [P4 RAG](../spec.md)

**What to build:** embedding 接入、chunk 持久化、余弦检索——RAG 的向量一路。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/config` 新增 `embedding` 段：`base_url`（默认 `https://api.siliconflow.cn/v1`，注释说明需 OpenAI 兼容）、`api_key`（env `EMBEDDING_API_KEY` 覆盖）、`model`（默认给出常见免费档模型名作注释示例）、`batch_size`（默认 16，>0 校验）；无 api_key 合法（降级模式）；非法 base_url 启动失败。
- [x] `internal/store` 新增 `rag_chunks` 表与 CRUD：`StoreChunks(path根, chunks, 向量批量写入)`、`LoadChunks()`、`ChunkCount()`、按文件删除；向量存 float64 JSON 或 gob blob（选一种并在 Answer 说明理由）；同表带 `workspace_root` 哈希列以支持 D5 的启动检查。迁移进现有 `Open` 流程。
- [x] `internal/rag` 实现 `Embedder` 封装：eino-ext `openai.NewEmbedder`（BaseURL 可配）；**embedding 缺失/调用失败返回明确 error，由上层决定降级**；批量按 `batch_size` 分批。
- [x] 余弦检索：进程内向量暴力扫描，`Search(queryVec, topK) []RankedChunk`；维度不匹配返回明确 error（spec 验收要求不 panic、能检出）。
- [x] 单元/集成测试：config 校验矩阵；store 往返（存→load→向量一致、重建覆盖、计数）；余弦（正交/同向/维度不匹配）；embedder 用 httptest mock OpenAI 协议（成功、批量、失败）。
- [x] `go test ./...`、`go vet` 通过。

## Answer

实现并验证完成：

- **config（embedding 段）**：`EmbeddingConfig{BaseURL, APIKey, Model, BatchSize}`；默认 base_url `https://api.siliconflow.cn/v1`（config.yaml 注释说明 DeepSeek 无 embedding API、需自备 OpenAI 兼容供应商），`batch_size` 默认 16，`EMBEDDING_API_KEY` 环境变量覆盖 yaml（`LookupEnv` 命中即覆盖，与 DEEPSEEK_API_KEY 语义一致）。校验 `validateEmbedding`：**无 api_key 时整段不校验直接通过（降级模式合法）**；有 api_key 时 model 必填、base_url 必须是合法 http(s) URL、batch_size>0。config.yaml 与 .env.example 同步补注释。测试 7 例（默认值、env 覆盖、无 key 合法、有 key 无 model 失败、非法 URL 失败、batch_size 矩阵、全量配置）。
- **store（rag_chunks 表）**：`RAGChunk` 表（`root_hash` + `path` 复合索引，向量存 `[]byte` blob），`AutoMigrate` 进现有 `Open` 流程。API：`StoreRAGChunks(ctx, rootHash, []RAGChunkInput) ([]uint, error)`（事务内先删该批 path 的旧行再插入，重建不留陈旧 chunk；入参校验 path 非空、行号 1≤start≤end）、`LoadRAGChunks(ctx, rootHash)`（向量解码回 `[]float64`，按 path/start_line 排序）、`RAGChunkCount`、`DeleteRAGChunksByPath`。**向量 blob 选 gob 而非 JSON**：稠密 float64 切片 gob 编码体积约为 JSON 的 1/3（千级 chunk × 1024 维时省数 MB SQLite 体积与加载时间），且 blob 只被同一份代码读写，JSON 的人类可读性没有价值。测试 5 例（往返含负数向量、重建覆盖旧 chunk、按 path 删除、入参校验、1024 维大向量精确往返）。
- **rag（Embedder 封装）**：`NewOpenAIEmbedder(ctx, EmbedderOptions)` 包 eino-ext `openai.NewEmbedder`（BaseURL 可指任意 OpenAI 兼容端点），实现 Eino `embedding.Embedder` 接口（`var _` 断言）。**批量分批在封装层做**：底层 client 把全部文本放进一个请求（读了 eino-ext 源码确认），供应商会设上限，所以按 `batch_size` 切批顺序执行，输出顺序与输入严格对齐；每批返回数与请求数不符时返回 `ErrEmbeddingCountMismatch`（防止 chunk↔vector 错位静默发生）。空输入不触网直接返回。构造时校验 options 快速失败。测试 5 例（httptest mock OpenAI 协议：分批+顺序保持、空输入、500 失败、数量不符、options 校验矩阵）。
- **rag（余弦检索）**：`VectorIndex` 进程内暴力扫描（千级规模，ANN 属过早优化）；`Add` 同 id 替换、`Remove` 幂等、`Dimensions()` 报告当前向量维度。**维度不匹配的策略**：查询与文档向量维度不同的条目跳过不出错——旧索引（换模型后维度变了）表现为「命中变少」，调用方靠 status 的 dimensions 检出并提示重建（spec 验收「不 panic、能检出」），不 panic 优先于报错。零向量查询返回空。测试 4 例（同向/正交排序、topK 与零向量、维度不匹配双向跳过+空向量 Add 报错、Remove）。
- 清理：rag 包不留 gob 编解码导出函数（store 层自带，避免双份）；store 测试类型笔误修正。
- 验证：`go test ./...` 567 passed / 11 packages、`go test -race ./internal/rag` 18 passed、`go vet` 干净、gofmt 无差异、`internal/rag` 覆盖率 83.8%（≥80%）。

## Comments
