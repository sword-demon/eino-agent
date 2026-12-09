# 03: 装配与 /api/skills 状态端点

**Spec:** [P6 Skills](../spec.md)

**What to build:** main.go 装配（扫描 → 注入 → 挂工具）与 `GET /api/skills` 端点。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] `cmd/server/main.go`：`cfg.Workspace.Root` 下 `skills/` 扫描（P6 首个装配点）；零技能整段跳过（零开销）；有技能时：`read_skill` 挂进 `subAgentTools`（与 knowledge_search/MCP 同层）、清单注入两个子 Agent instruction、`httpx.Deps.Skills = loader`。装配逻辑抽独立函数 + 单测（照 P5 `connectMCPServers` 先例）。
- [ ] `internal/httpx/skills.go`：`Skills` 依赖为窄接口（只暴露清单查询，照 `mcpStatuser`/`ragIndexer` 模式）；`GET /api/skills` 返回 `{skills: [{name, description}]}` 信封；依赖 nil 时不挂载路由（404，防 typed-nil——照 P5 的真 nil 接口守卫）。
- [ ] `internal/dto`：响应类型（tools 数组 nil 归一为空数组的惯例若有对应则照做）。
- [ ] 集成测试：端点信封逐字段断言；无依赖时 404。

## Answer

待实现

## Comments
