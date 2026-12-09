# 04: 索引管道与 HTTP API

**Spec:** [P4 RAG](../spec.md)

**What to build:** 仓库→chunk→embedding→SQLite 的索引管道；`POST /api/rag/index` 与 `GET /api/rag/status`。

**Blocked by:** 03

**Status:** ready-for-agent

- [ ] `internal/rag` 索引管道：遍历工作区根（复用 workspace 扫描口径：跳过二进制、超限文件、.git 等）→ 分块（ticket 01）→ 按文件哈希跳过未变化 → 新变化文件批量 embedding（有 embedder 时）→ 写 SQLite（ticket 02）；返回 `{files, chunks, skipped, duration_ms}`。无 embedder 时照常建文本索引（BM25 可用），仅跳过向量化。
- [ ] `internal/httpx` 新增两个端点（router + handler + DTO）：`POST /api/rag/index`（body 可选 `path`，默认工作区根；越界 400 信封）与 `GET /api/rag/status`；RAG 未初始化（如极端配置）时端点返回内部错误信封而不是 panic。
- [ ] `cmd/server/main.go` 装配：embedding 配置 → embedder（或 nil）→ rag 模块 → 挂工具与端点；启动时执行 D5 检查（workspace_root 哈希不匹配记 Warn）——03 评审记债：该检查按原票面在 03 交付，但 retriever 不持有 workspace 根路径，归属索引管线，移到本票。
- [ ] 集成测试：httptest 全链路（临时工作区 → index → status → 检索）；重建幂等断言（第二次全部 skipped）；越界 path 400；无 embedding 配置的降级索引。
- [ ] `go test ./...`、`go vet` 通过；`internal/httpx` 覆盖率不低于 80%。

## Answer

待实现

## Comments
