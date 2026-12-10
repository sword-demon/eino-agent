# 03: 文档与整体验证

**Spec:** [P14 Mermaid 渲染](../spec.md)

**Status:** resolved

**Blocked by:** 01, 02

- [x] README/GLOSSARY/ADR0014；npm 与 Go 门槛、差异检查及工单收尾。

## Answer

README 只收 Mermaid，完整工具时间线/usage 继续延期；GLOSSARY 新增图表渲染；ADR0014 共 20 行，明确 supersedes ADR0013 延期，不改旧 ADR。npm ci 安装 311 包，build 通过，40 tests passed。go build ./...、go vet ./...、go test ./... -count=1 与 ./scripts/coverage.sh 通过（httpx 84.4%、所有 core ≥80%）。不跑模型 e2e。浏览器与 dev server 已退出，一次性夹具移至 scratch。

## Comments

评审跟进：撤回全局 null CORS，改为固定路径经典沙箱 bundle，无 CORS 扩权；显式消息 type、单任务门闩及来源/ID/theme/字符校验。队列超时/排队取消/失败恢复/伪造消息/重复 ready 与 StrictMode 回归已补，npm test 43 passed。maxEdges 仅约束 Mermaid 支持图型，不是通用消息数上限。本轮待安全复审。
