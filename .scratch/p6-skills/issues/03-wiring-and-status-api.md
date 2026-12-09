# 03: 装配与 /api/skills 状态端点

**Spec:** [P6 Skills](../spec.md)

**What to build:** main.go 装配（扫描 → 注入 → 挂工具）与 `GET /api/skills` 端点。

**Blocked by:** 02

**Status:** resolved

- [x] `cmd/server/main.go`：`cfg.Workspace.Root` 下 `skills/` 扫描（P6 首个装配点）；零技能整段跳过（零开销）；有技能时：`read_skill` 挂进 `subAgentTools`（与 knowledge_search/MCP 同层）、清单注入两个子 Agent instruction、`httpx.Deps.Skills = loader`。装配逻辑抽独立函数 + 单测（照 P5 `connectMCPServers` 先例）。
- [x] `internal/httpx/skills.go`：`Skills` 依赖为窄接口（只暴露清单查询，照 `mcpStatuser`/`ragIndexer` 模式）；`GET /api/skills` 返回 `{skills: [{name, description}]}` 信封；依赖 nil 时不挂载路由（404，防 typed-nil——照 P5 的真 nil 接口守卫）。
- [x] `internal/dto`：响应类型（tools 数组 nil 归一为空数组的惯例若有对应则照做）。
- [x] 集成测试：端点信封逐字段断言；无依赖时 404。

## Answer

**实现**（4 个文件 + 2 个测试文件）：

- `internal/skill` 增 `Registry`（`NewRegistry(skills)` / `(*Registry).List()`）：持有扫描结果的最小载体——nil *Registry 是特性关闭态（`NewRegistry(nil/空)` 返回 nil），`List()` 对 nil 接收者安全返回 nil。给 httpx 的窄接口 `skillLister { List() []skill.Skill }` 直接复用 `skill.Skill` 类型（照 `mcpStatuser` 直接用 `mcp.ServerState` 的先例，不重声明）。
- `internal/httpx/skills.go`：`GET /api/skills` → `{code:0, data:{skills:[{name, description}]}}`；`result` 预分配 len 容量、空清单天然序列化为 `[]` 而非 null（`make(..., 0, len)` 的既有惯例）。`router.go`：`Deps.Skills skillLister` + handler 字段 `skillsSource`（与局部变量 `skills` 撞名，取更明确的字段名）+ `if deps.Skills != nil` 条件挂载。
- `cmd/server/main.go`：`loadSkills(root, logger)`（`skill.Load(filepath.Join(root, "skills"), ...)`，Load 内错误已降级，扫描级失败 Warn 返 nil）+ `skillSection(registry)`（nil 返空串）+ `httpxDepsSkills` 接口别名（照 P5 typed-nil 守卫：`var skillStatus httpxDepsSkills` 真 nil 接口，非 nil 时才赋值）。装配序：扫描 → `skill.NewSkillTool(list, cfg.Tools.ReadMaxChars)` 挂 `subAgentTools` → `skillStatus` 供端点；两个子 Agent instruction 尾部拼 `skillSection(skills)`——零技能时拼空串，instruction 原样（02 票的 Names 在此接线）。
- 测试：`cmd/server/skills_test.go` 3 例（无目录 nil registry + 空 section、有技能 registry + section 渲染 + 接口满足、工具构造含 maxRunes=0 fail-fast）；`internal/httpx/skills_integration_test.go` 2 例（信封逐字段、无依赖 404）。

**验证**：`go test ./...` 647 passed（新增 17）、`go vet`/gofmt 干净、`internal/skill` 覆盖率 84.2%（Registry 与工具路径合并计入）。

**偏离申报**：dto 无需 nil 归一（skills 是对象数组、`make` 预分配已保证 `[]`）；02 票 Answer 里「拼接发生在 03 票」的承诺在本票兑现。

## Comments
