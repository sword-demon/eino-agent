# 05: 文档、ADR-0006 与整体验收

**Spec:** [P6 Skills](../spec.md)

**What to build:** README/GLOSSARY/ADR 收尾与整体核对。

**Blocked by:** 04

**Status:** ready-for-agent

- [ ] `README.md`：新增「Skills（技能注入）」小节（目录约定、frontmatter 格式、read_skill 工作方式三段式）；`/api/skills` 端点行；目录段补 `internal/skill/`；「P1 不包含」移除 Skills。
- [ ] `GLOSSARY.md`：补 **Skill（技能）** 词条（External Tools 组或新组，按需）。
- [ ] `docs/adr/0006-skills-as-scan-once-whitelist-read.md`：记录 D1（Claude Code 格式）、D3（清单常驻 + 按需读取）、D4（白名单读取结构性防穿越）、D6（frontmatter 自解析不引 YAML 库）。
- [ ] 整体验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后置 spec `resolved`（先跑整体核对再改状态，Acceptance 复选框一并勾上）。

## Answer

待实现

## Comments
