# 01: 分块与 BM25 检索

**Spec:** [P4 RAG](../spec.md)

**What to build:** 纯 Go 分块器与 BM25 打分器——RAG 的两块地基，均不依赖 embedding。

**Blocked by:**

**Status:** resolved

- [x] `internal/rag` 新增分块器：按行窗口切（默认 60 行、重叠 10 行，常量可先写死），产出 `[]Chunk{Path, StartLine, EndLine, Content, Hash}`；空文件、纯空行文件产出 0 块；末尾不足窗口的尾块保留。跳过二进制与超长行文件（复用/对齐 `tools` 的文件大小限制口径）。
- [x] BM25 打分器：自实现（D3，不引 cgo 与第三方搜索库），`k1=1.5, b=0.75`；`Index(docs) / Score(query) []RankedDoc` 或等价 API；对中文按字符 bigram 分词、ASCII 按词干化前的单词切分（简单规则即可，不引分词库）；空 query 返回空。
- [x] 单元测试：分块（行数边界、重叠正确、尾块、空文件）；BM25（已知小语料上的排序断言——含 query 词的文档得分高于不含的、多命中词排前；空 query；重复词 query 不崩溃）。
- [x] `go test ./internal/rag`、`go vet` 通过。

## Answer

实现并验证完成：

- 新包 `internal/rag`，文件 `bm25.go` 一份（分块器 + 分词器 + BM25 索引，两块地基共用分词）。
- **分块器 `ChunkLines(path, content)`**：60 行窗口、10 行重叠（`chunkWindowLines`/`chunkOverlapLines` 常量）；产出 `[]Chunk{Path, StartLine, EndLine, Content, Hash}`，Hash 为内容 SHA-256 前 8 字节 hex（索引重建比对用，ticket 04 的幂等跳过靠它）。跳过规则对齐 `internal/tool/workspace.go` 既有口径：含 NUL 字节视为二进制、超过 `maxChunkFileBytes = 512KB` 跳过（与 `search_max_file_bytes` 默认一致）；空文件与纯空行文件产出 0 块（先裁掉尾部空行再判断）；全空白的重叠窗口跳过。
- **分词器 `Tokenize`**：ASCII 字母数字连续段为小写单词，`_` 作分隔符（`user_id` → `user`、`id`，符合查询直觉）；CJK 连续段按字符 bigram（「处理用户」→ `处理/理用/用户`），单字单独成词保底一字符查询；这就不需要分词库。
- **BM25 `BM25Index`**：Okapi BM25，`k1=1.5, b=0.75`，IDF 用带 1 平滑的规范式 `ln(1 + (N-df+0.5)/(df+0.5))`；`Add(id, text)` 支持同 id 重加（先 Remove 再贡献，ticket 04 的单文件重建可用）；`Search(query, topK)` 只对含任一 query 词的文档打分——**不含任何词的文档不进结果集**（score=0 的文档占位会稀释 topK，这是 BM25 的标准语义）；重复 query 词按去重后的词集计分（重复不改变排序）；topK 用插入排序截断（候选集是全语料但只要前 K）。空 query、未知词、topK≤0 返回 nil。
- 测试 `bm25_test.go`（9 例）：130 行文件切 3 块且窗口 `[1,60]/[51,110]/[101,130]`（重叠行 51 同时出现在第 1、2 块）；3 行尾块；空/纯空行 0 块；二进制（NUL）与超长文件跳过；中英混排分词精确序列；小语料排序（两篇双词命中文档排在前面且短文档 d3 因长度归一化压过长文档 d1，不含词的 d2 不出现）；空 query/未知词返回空；重复词 query 不崩溃且命中；topK 截断。
- 修正过程：初版把 `_` 保留在 ASCII 词内，与「按单词切分」的 ticket 要求不符，改为分隔符；初版测试期望「不含词文档以 0 分占位」不符合 BM25 语义，改为不进结果集。
- 验证：`go test ./internal/rag -race` 9 passed、`go vet ./...` 干净、gofmt 无差异、`go test ./...` 544 passed / 11 packages。

## Comments
