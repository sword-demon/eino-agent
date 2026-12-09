# 06: e2e、文档与 ADR

**Spec:** [P4 RAG](../spec.md)

**What to build:** 真实 Key e2e、README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 05

**Status:** resolved

- [x] `scripts/e2e.sh` 新增 RAG 场景（有 embedding 配置时）：`POST /api/rag/index` 索引 demo 仓库 → `/api/rag/status` 字段一致（files/chunks/has_embedding=true）→ 语义查询检索返回带路径行号结果 → `project_qa` 会话提问，断言回答引用检索命中的真实路径。`EMBEDDING_API_KEY` 缺失时该场景断言降级链路（status `has_embedding=false`、检索仍返回 BM25 结果）后跳过语义断言——两种模式都必须 PASS。
- [x] `README.md`：embedding 配置段（含「DeepSeek 无 embedding API，需自备兼容供应商」说明）、RAG 端点表两行、「检索增强（RAG）」小节（索引/检索/降级三段式）；「P1 不包含」移除 RAG。
- [x] `GLOSSARY.md` 补 **Chunk（分块）**、**Embedding（向量化）**、**RRF（倒数排名融合）** 三词条。
- [x] `docs/adr/0004-retrieval-in-process-sqlite-over-vector-db.md`：记录 D1（SQLite+内存暴力检索）、D3（BM25 自实现）、D5（手动索引生命周期）、D6（工具化而非 graph 节点）。
- [x] 整体验收：`go test ./...`、`go test -race ./internal/rag`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（沿用 P2/P3 收尾流程：先跑整体核对再改状态）。
- [x] spec 张力裁决（05 评审记债）：验收第 51 行「维度不匹配→返回空结果」与 D7「降级不影响问答」冲突——现实现（Warn + 弃向量路 + BM25 照常）符合 D7 精神，在本票收尾时二选一：改实现按字面「空结果」，或改 spec 验收文字为「向量路返回空、BM25 照常」，并在 ADR-0004 记一句。

## Answer

P4 收尾票，全部完成：

- **e2e 场景 E（`scripts/e2e.sh`）**：插在可观测性断言之后、配额场景之前。断言链：索引前 status 为空 → `POST /api/rag/index`（files≥3、chunks≥3、skipped=0）→ 第二次索引幂等（全部 skipped）→ 索引后 status 与 index 结果一致、`last_indexed_at` 非空 → `project_qa` 提问（要求优先 knowledge_search）→ 断言 `tool_result` 事件（name=knowledge_search）携带 `auth/auth.go` 真实路径 + 回答引用 `auth/auth.go:N`。**双模式**：`HAS_EMBEDDING` 从 status JSON 读取——`true` 时追加语义断言（同义改写「用户身份凭证验证」不含 Login 字样也能命中 credentials/passwords 块）；`false` 时打印降级说明跳过语义断言（BM25 链路已被主断言覆盖）。实测环境无 `EMBEDDING_API_KEY`，降级模式 PASS；语义模式断言已就位，配 Key 即生效。
- **README**：配置段加 `EMBEDDING_API_KEY/BASE_URL/MODEL` 三行（DeepSeek 无 embedding API 需自备供应商的说明在「检索增强（RAG）」小节）；端点表加 `/api/rag/index`、`/api/rag/status` 两行；新增「检索增强（RAG）」小节（索引/检索/降级三段式，指向 ADR-0004）；「P1 不包含」移除 RAG 并注明已随 P4 落地；目录表补 `internal/rag` 行；config.yaml 变量清单补 `embedding`。
- **GLOSSARY**：新增 `### Retrieval` 分组三词条——Chunk（分块）、Embedding（向量化）、RRF（倒数排名融合），格式与既有词条一致（定义 + _Avoid_）。
- **ADR-0004**：`docs/adr/0004-retrieval-in-process-sqlite-over-vector-db.md`——D1（SQLite+内存暴力余弦，拒绝 Milvus/ANN 的理由）、D3（BM25 纯 Go 自实现，拒绝 FTS5 的 cgo 代价）、D5（手动触发+启动哈希检查，拒绝 watcher）、D6（工具化接入，拒绝 graph 节点）各一条 Considered Option；Consequences 含重启恢复、供应商可插拔可缺省、降级链路统一，以及 **spec 张力裁决**（见下）。
- **spec 张力裁决**：选「改 spec 验收文字」——验收第 51 行改为「记 Warn，向量路返回空、BM25 照常返回，不 panic——裁决见 ADR-0004」；ADR-0004 Consequences 记录裁决理由（字面「返回空结果」会让语义陈旧直接拖垮可用的关键词检索）；05 工单 checklist 的旧引用同步修订。
- **验收门**：`go test ./...` 604 passed / 11 packages；`go test -race ./internal/rag` 88 passed（修复一处测试缺陷：`Dimensions()` 对混合维度索引返回「任一」存储维度——map 迭代顺序随机，race 下暴露为断言抖动，改为只在同维度索引上断言 + 注释说明）；`go vet` 干净；`internal/rag` 覆盖率 85.6%（≥80%）；`./scripts/e2e.sh` 五场景 + 可观测性全 PASS。验收门全绿后 spec 已置 `resolved`。

## Comments
