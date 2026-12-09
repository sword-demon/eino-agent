# 01: 分块与 BM25 检索

**Spec:** [P4 RAG](../spec.md)

**What to build:** 纯 Go 分块器与 BM25 打分器——RAG 的两块地基，均不依赖 embedding。

**Blocked by:**

**Status:** ready-for-agent

- [ ] `internal/rag` 新增分块器：按行窗口切（默认 60 行、重叠 10 行，常量可先写死），产出 `[]Chunk{Path, StartLine, EndLine, Content, Hash}`；空文件、纯空行文件产出 0 块；末尾不足窗口的尾块保留。跳过二进制与超长行文件（复用/对齐 `tools` 的文件大小限制口径）。
- [ ] BM25 打分器：自实现（D3，不引 cgo 与第三方搜索库），`k1=1.5, b=0.75`；`Index(docs) / Score(query) []RankedDoc` 或等价 API；对中文按字符 bigram 分词、ASCII 按词干化前的单词切分（简单规则即可，不引分词库）；空 query 返回空。
- [ ] 单元测试：分块（行数边界、重叠正确、尾块、空文件）；BM25（已知小语料上的排序断言——含 query 词的文档得分高于不含的、多命中词排前；空 query；重复词 query 不崩溃）。
- [ ] `go test ./internal/rag`、`go vet` 通过。

## Answer

待实现

## Comments
