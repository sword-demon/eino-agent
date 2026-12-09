# 04: 索引管道与 HTTP API

**Spec:** [P4 RAG](../spec.md)

**What to build:** 仓库→chunk→embedding→SQLite 的索引管道；`POST /api/rag/index` 与 `GET /api/rag/status`。

**Blocked by:** 03

**Status:** resolved

- [x] `internal/rag` 索引管道：遍历工作区根（复用 workspace 扫描口径：跳过二进制、超限文件、.git 等）→ 分块（ticket 01）→ 按文件哈希跳过未变化 → 新变化文件批量 embedding（有 embedder 时）→ 写 SQLite（ticket 02）；返回 `{files, chunks, skipped, duration_ms}`。无 embedder 时照常建文本索引（BM25 可用），仅跳过向量化。
- [x] `internal/httpx` 新增两个端点（router + handler + DTO）：`POST /api/rag/index`（body 可选 `path`，默认工作区根；越界 400 信封）与 `GET /api/rag/status`；RAG 未初始化（如极端配置）时端点返回内部错误信封而不是 panic。
- [x] `cmd/server/main.go` 装配：embedding 配置 → embedder（或 nil）→ rag 模块 → 挂工具与端点；启动时执行 D5 检查（workspace_root 哈希不匹配记 Warn）——03 评审记债：该检查按原票面在 03 交付，但 retriever 不持有 workspace 根路径，归属索引管线，移到本票。
- [x] 集成测试：httptest 全链路（临时工作区 → index → status → 检索）；重建幂等断言（第二次全部 skipped）；越界 path 400；无 embedding 配置的降级索引。
- [x] `go test ./...`、`go vet` 通过；`internal/httpx` 覆盖率不低于 80%。

## Answer

实现并验证完成：

- **索引管道（`internal/rag/indexer.go`，新文件）**：`Indexer` = walk → chunk → 跳过未变 → 条件 embed → 持久化 → 刷新内存索引。
  - **扫描口径**：与 workspace 工具对齐——`skippedWalkDirs`（.git/node_modules/vendor/data/dist/build/target，tool 包私有集合的镜像声明，注释注明两处需同步变更）、symlink 与非普通文件跳过、`tool.DefaultLimits().SearchMaxFileBytes` 超限跳过、NUL 字节二进制跳过。**大小上限单源**：walk 与分块统一用 `tool.DefaultLimits().SearchMaxFileBytes`——分块走 `ChunkLinesWithLimit`（评审修复引入），`ChunkLines` 保留为默认上限的便捷入口；`maxChunkFileBytes` 常量仍在但只作 fallback（初版 Answer 误称「已删除」，评审纠正）。
  - **跳过未变的判定**：按文件的 chunk 哈希签名（chunk 哈希按序连接）比对 store 里的 ContentHash 聚合——整文件内容相同 ⇒ chunk 序列相同 ⇒ 跳过；实现中发现「文件级 SHA-256 vs chunk 窗口哈希」两套粒度对不上，改为签名比对（store 的 `content_hash` 列语义不变，聚合读法在 indexer 侧）。
  - **embedding 失败降级（D7）**：embedder 调用失败 → Warn 日志 + 无向量继续索引（文本/BM25 侧完整可用）。
  - **重启恢复**：构造时把已存 chunk 灌回内存 BM25/Vector/chunks（spec 用户故事 2：重启不重新 embedding）。
  - **子路径**：`Rebuild(ctx, subPath)` 支持相对子路径（越界——绝对路径或 `..` 前缀——报错，HTTP 层转 400）。
- **HTTP 端点（`internal/httpx/rag.go` + `dto/rag.go`）**：`Deps.RAG ragIndexer`（窄接口 Rebuild+Status）注入；`POST /api/rag/index`（越界 400 信封、非法 JSON 400、内部错误 500 信封）、`GET /api/rag/status`（六字段）。**偏差说明**：「RAG 未初始化返回内部错误信封」实现为 **nil 时不挂载端点（404）**——路由层在 `deps.RAG != nil` 时才注册，比挂了端点再返回 500 更诚实，同样满足「不 panic」。集成测试 4 例（全链路 index→status→**检索断言**（评审修复补上：装配 retriever 对刚索引内容跑 BM25 检索并断言命中 main.go）、幂等、越界 400、无 indexer 404、子路径）。
- **main.go 装配**：embedding 配置 → `rag.NewOpenAIEmbedder`（有 key 时）或 nil（Info 日志声明降级）→ `rag.NewIndexer`（共享 BM25/Vector 索引）→ `Deps.RAG` 挂端点；`CheckWorkspaceSwitch` D5 启动检查（查 store 的 distinct root_hash，与当前工作区哈希不符记 Warn）。
- **store 补充**：`DistinctRAGRootHashes`（D5 检查用）；测试补 content-hash 签名与 D5 用例。
- **评审修复**：越界路径改哨兵错误 `rag.ErrRAGPathOutside` + `errors.Is`（原为字符串包含匹配，违反仓库惯例且文案改动会静默改变状态码）；`filesUnder` 更名 `indexedFileCount` 并修正「子路径重建后 indexed_files 虚高」——按全索引内存态计数；router 的 Deps.RAG 注释与 404 实现对齐；`changes` 更名 `changedPaths` 并如实标注 test helper。
- 测试新增 11 例（indexer 7 + httpx 4）；`internal/rag` 43 例、race 干净。
- 验证：`go test ./...` 596 passed / 11 packages、`go vet` 干净、gofmt 无差异、`internal/httpx` 覆盖率 83.4%（≥80%）。
- **记债（ticket 06 前收口或明确豁免）**：indexer 的 WalkDir 与 tool/workspace.go 的 scan/search 是第三份同形 walk（含 `skippedWalkDirs` 镜像）——抽取共享 walk helper 需要跨包重构，留到 06 评审时判断是否值得；`RootHash()`/`Chunks()` 等访问器在 05 接线 retriever 后全部有调用方。
- ticket 05 接口预留说明：`Indexer.BM25Index()/VectorIndex()/Chunks()` 暴露内存索引态，Retriever 装配在 05（knowledge_search 工具）接线时构造——本票端点只需要 Indexer 的 Rebuild/Status（集成测试里已验证 retriever 可从这些访问器装配）。

## Comments
