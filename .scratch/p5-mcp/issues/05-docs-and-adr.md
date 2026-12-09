# 05: 文档、ADR-0005 与整体验收

**Spec:** [P5 MCP](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** ready-for-agent

- [ ] `README.md`：MCP 配置段说明（servers 各字段表）、`/api/mcp/servers` 端点行、「MCP 工具接入」小节（连接/桥接/降级三段式）；「P1 不包含」移除 MCP。
- [ ] `GLOSSARY.md`：补 **MCP（Model Context Protocol）**、**MCP Server（工具服务器）**、**Transport（传输通道）** 等词条（按需增删）。
- [ ] `docs/adr/0005-mcp-tools-via-official-sdk-and-prefix-naming.md`：记录 D1（官方 go-sdk + officialmcp 桥接）、D3（前缀命名）、D4（失败隔离）、D5（不做 server 角色）。
- [ ] 整体验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（沿用 P2/P3/P4 收尾流程：先跑整体核对再改状态）。

## Answer

待实现

## Comments
