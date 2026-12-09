# 05: 文档、ADR-0006 与整体验收

**Spec:** [P6 Skills](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** resolved

- [x] `README.md`：新增「Skills（技能注入）」小节（目录约定、frontmatter 格式、read_skill 工作方式三段式）；`/api/skills` 端点行；目录段补 `internal/skill/`；「P1 不包含」移除 Skills。
- [x] `GLOSSARY.md`：补 **Skill（技能）** 词条（External Tools 组或新组，按需）。
- [x] `docs/adr/0006-skills-as-scan-once-whitelist-read.md`：记录 D1（Claude Code 格式）、D3（清单常驻 + 按需读取）、D4（白名单读取结构性防穿越）、D6（frontmatter 自解析不引 YAML 库）。
- [x] 整体验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（先跑整体核对再改状态，Acceptance 复选框一并勾上）。

## Answer

**README.md**：
- 新增「Skills（技能注入）」小节（位置照 MCP 惯例，紧跟「MCP 工具接入」）：SKILL.md 示例（frontmatter name=目录名注释 + 正文定位说明）+ 清单/读取/关闭三段式（启动扫描一次改技能=重启、白名单语义与 `read_max_chars` 截断、无目录零开销关闭）。
- HTTP API 表加 `GET /api/skills` 行（注明无技能目录时 404）；目录段补 `internal/skill/`；「P1 不包含」移除 Skills，补「Skills 已随 P6 落地」一句。

**GLOSSARY.md**：External Tools 组补 **Skill（技能）** 词条（程序性知识定位，与 **MCP** 的确定性工具互补；交叉引用**子 Agent**）。

**docs/adr/0006-skills-as-scan-once-whitelist-read.md**：照 0005 体例。Considered 记录 D6（自解析 vs YAML 库：两个扁平键不值得依赖）、D3（清单常驻+按需读取 vs 语义检索自动注入：不把 RAG 造第二遍）、D4（白名单 map vs 路径拼接+校验：穿越结构性不可能而非被拦截）、D2（扫描一次 vs watcher）、主 Agent 不持有；Consequences 记录上下文成本固定、坏文件不阻塞、读取语义对齐内置 read（4MB+Redact+截断，无续读游标的取舍）、其余 frontmatter 字段被忽略。

**整体验收结果**：`go test ./...` 647 passed、`go vet` 干净、`./scripts/coverage.sh` 通过（`internal/skill` 93.1% ≥ 80%）、`./scripts/e2e.sh` 七场景全绿（真实 DeepSeek Key，含场景 G：技能端点 + read_skill 载荷 + 回答标记 SKILLMARK-E2E-8271）。spec.md 已置 `Status: resolved` 并勾齐 8 条 Acceptance。

**过程记录**：e2e 第一轮场景 B 偶发失败（模型这次引用 auth.go:16/19 函数体内部行而非含 "Login" 字面量的签名行，断言 `any("Login" in lines[n-1])` 落空）——既有断言下的模型输出抖动，与本票改动无关，重跑全绿。

## Comments
