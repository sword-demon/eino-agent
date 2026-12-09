# 06: e2e、文档与 ADR

**Spec:** [P4 RAG](../spec.md)

**What to build:** 真实 Key e2e、README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 05

**Status:** ready-for-agent

- [ ] `scripts/e2e.sh` 新增 RAG 场景（有 embedding 配置时）：`POST /api/rag/index` 索引 demo 仓库 → `/api/rag/status` 字段一致（files/chunks/has_embedding=true）→ 语义查询检索返回带路径行号结果 → `project_qa` 会话提问，断言回答引用检索命中的真实路径。`EMBEDDING_API_KEY` 缺失时该场景断言降级链路（status `has_embedding=false`、检索仍返回 BM25 结果）后跳过语义断言——两种模式都必须 PASS。
- [ ] `README.md`：embedding 配置段（含「DeepSeek 无 embedding API，需自备兼容供应商」说明）、RAG 端点表两行、「检索增强（RAG）」小节（索引/检索/降级三段式）；「P1 不包含」移除 RAG。
- [ ] `GLOSSARY.md` 补 **Chunk（分块）**、**Embedding（向量化）**、**RRF（倒数排名融合）** 三词条。
- [ ] `docs/adr/0004-retrieval-in-process-sqlite-over-vector-db.md`：记录 D1（SQLite+内存暴力检索）、D3（BM25 自实现）、D5（手动索引生命周期）、D6（工具化而非 graph 节点）。
- [ ] 整体验收：`go test ./...`、`go test -race ./internal/rag`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（沿用 P2/P3 收尾流程：先跑整体核对再改状态）。
- [ ] spec 张力裁决（05 评审记债）：验收第 51 行「维度不匹配→返回空结果」与 D7「降级不影响问答」冲突——现实现（Warn + 弃向量路 + BM25 照常）符合 D7 精神，在本票收尾时二选一：改实现按字面「空结果」，或改 spec 验收文字为「向量路返回空、BM25 照常」，并在 ADR-0004 记一句。

## Answer

待实现

## Comments
