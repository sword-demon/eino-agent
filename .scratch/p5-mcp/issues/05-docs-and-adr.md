# 05: 文档、ADR-0005 与整体验收

**Spec:** [P5 MCP](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** resolved

- [x] `README.md`：MCP 配置段说明（servers 各字段表）、`/api/mcp/servers` 端点行、「MCP 工具接入」小节（连接/桥接/降级三段式）；「P1 不包含」移除 MCP。
- [x] `GLOSSARY.md`：补 **MCP（Model Context Protocol）**、**MCP Server（工具服务器）**、**Transport（传输通道）** 等词条（按需增删）。
- [x] `docs/adr/0005-mcp-tools-via-official-sdk-and-prefix-naming.md`：记录 D1（官方 go-sdk + officialmcp 桥接）、D3（前缀命名）、D4（失败隔离）、D5（不做 server 角色）。
- [x] 整体验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（沿用 P2/P3/P4 收尾流程：先跑整体核对再改状态）。

## Answer

**README.md**：
- 配置总览行补 `mcp` 段；HTTP API 表加 `GET /api/mcp/servers` 行（注明未配置时 404 不挂载）。
- 新增「MCP 工具接入」小节（位置照「检索增强（RAG）」惯例，紧跟 RAG）：YAML 示例（stdio 全字段 + http/tools/enabled 注释态）+ 六字段表（name/transport/command·args·env/url/tools/enabled）+ 连接/桥接/降级三段式（官方 go-sdk 生命周期、`<server>_<tool>` 前缀与描述头、三层失败隔离与「stdio 挂掉不自动重启，重连=重启」）。
- 「P1 不包含」移除 MCP 客户端，补一句「MCP 客户端已随 P5 落地（见「MCP 工具接入」）」；目录段补 `internal/mcp/` 行。

**GLOSSARY.md**：新增 `### External Tools` 组，四个词条——MCP（Model Context Protocol）、MCP 服务器（MCP Server）、Transport（传输通道）、前缀名（Prefixed Tool Name），均按既有格式（加粗术语 + 一句话定义 + `_Avoid_` 行），术语间用既有词（**工具**、**子 Agent**、**降级**）交叉引用。

**docs/adr/0005-mcp-tools-via-official-sdk-and-prefix-naming.md**：照 0004 体例（决策一句话 + Considered Options + Consequences）。Considered 记录 D1（官方 go-sdk vs mark3labs、官方 SDK 桥接 vs 自写）、D3（前缀 vs 映射表）、D4（错误信封 vs run error，含 Redact）、D5（不做 server 角色）；Consequences 记录三层失败隔离、无热插拔、白名单/开关语义、只桥接 tools。

**整体验收结果**：`go test ./...` 630 passed、`go vet` 干净、`./scripts/coverage.sh` 通过（`internal/mcp` 84.3% ≥ 80%）、`./scripts/e2e.sh` 六场景全绿（含场景 F：calc 连接 + `calc_add` 真实调用 + ghost 降级）。spec.md 已置 `Status: resolved`。

## Comments
