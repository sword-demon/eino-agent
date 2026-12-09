# 检索落在进程内 SQLite + 内存，BM25 自实现

RAG（`internal/rag`）不引入外部向量库：向量以 gob blob 存 SQLite（`rag_chunks` 表），启动时全量加载进内存，查询时暴力余弦扫描；BM25 同为纯 Go 进程内实现（k1=1.5、b=0.75，ASCII 词 + CJK bigram 分词）；两路召回用 RRF（k=60）融合，不设权重旋钮。检索以 `knowledge_search` **工具**进入子 Agent 工具集（`tool.KnowledgeRetriever` 窄接口，rag 包不依赖 tool 包），`project_qa` 提示词引导优先使用，不把 retriever 编进 graph 编排。

## Considered Options

- **Milvus 等外部向量库 + ANN 索引**：语义最标准，但把「clone 下来就能跑、curl 验收」的前提绑上 docker-compose；检索规模是「一个仓库的代码块」（千级），暴力余弦毫秒级，引入外部中间件属过早优化。等 chunk 到 10 万级或多副本共享索引再议。
- **SQLite FTS5 / blevesearch 做 BM25**：FTS5 需要 cgo，违背纯 Go 部署；blevesearch 能力远超需要。BM25 打分核心约百行，自实现可控且是学习内容。
- **文件 watcher 自动重建**：本地单用户场景下索引陈旧的风险用「手动触发 + 启动检查」覆盖已足够——`POST /api/rag/index` 手动重建（按 chunk 哈希跳过未变文件），启动时比对索引根哈希与当前工作区，不符记 Warn。watcher 的事件去重、防抖与跨平台差异是纯成本。
- **retriever 编进 graph 节点**：当前 ADK 闭环以工具为核心，检索作为工具可被两个子 Agent 按需调用并自然进入事件流（tool_call/tool_result）；graph 编排留到有真实组合需求时。
- **维度不匹配即报错/返回空**：见下方 Consequences——与「降级不影响问答」的裁决合并记录。

## Consequences

- **重启即恢复索引**：chunk 与向量随 `rag_chunks` 表持久化，启动全量灌回内存；千级 chunk × 1024 维 float64 ≈ 数 MB，代价可忽略。
- **embedding 供应商可插拔且可缺省**：`embedding.base_url/api_key/model` 三项配置对接任意 OpenAI 兼容供应商（DeepSeek 自身无 embedding API）；无 api_key 时 RAG 降级为纯 BM25——启动 Info 日志显式说明，不是静默失败。
- **维度不匹配的裁决（spec 张力收口）**：spec 验收「维度不匹配→返回空结果」与 D7「降级不影响问答」冲突。裁决为**改 spec 验收文字**：旧维度向量在余弦扫描中被跳过（不 panic），向量路视为无命中、BM25 照常返回——实现保留「Warn + 弃向量路 + BM25 照常」，符合 D7 精神；「返回空结果」字面执行会让语义陈旧直接拖垮可用的关键词检索。
- **降级链路统一**：embedding 调用失败、索引为空、向量路异常，都降级为 BM25 结果（或空结果）+ 日志，检索函数不返回 error（`knowledge_search` 工具层再把空结果/失败转为对模型可读的 note）。
