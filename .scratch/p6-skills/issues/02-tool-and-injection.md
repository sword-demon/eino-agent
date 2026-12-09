# 02: read_skill 工具与提示词注入

**Spec:** [P6 Skills](../spec.md)

**What to build:** `read_skill` 工具（白名单读取）与子 Agent instruction 的技能清单注入。

**Blocked by:** 01

**Status:** resolved

- [x] `tool.NewSkillTool(skills []skill.Skill, maxChars int)`：InvokableTool，参数 `{"name": string}`；命中清单返回对应 SKILL.md 全文（超 `maxChars` 截断，沿用内置 read 工具的截断语义）；未命中返回错误信封（`tool.EncodeError`，与内置工具一致）。参数 JSON 解析失败同样返回错误信封。
- [x] 白名单语义（D4）：文件路径取自清单 `Path` 字段，工具参数永不拼接进路径——测试钉住「name 含 `../` 或绝对路径时必须未命中」。
- [x] 提示词注入：`agent` 包提供把技能清单渲染成「可用技能」段的能力（一行一项：`- name: description`），追加到两个子 Agent instruction 尾部；零技能时不追加（instruction 原样）。
- [x] 工具经 `tool.NewObserved` 包装（P5 导出的共享事件通道），tool_call/tool_result 事件链与内置工具一致。
- [x] 单元测试：命中读取、未命中信封、截断、白名单（`../` 拒绝）、注入渲染（有技能/零技能两态）。

## Answer

**实现**（`internal/skill/tool.go` + 测试）：

- `NewSkillTool(skills []Skill, maxRunes int)`：落点从工单写的 `tool` 包改为 `skill` 包——skill.Skill 类型已在 `internal/skill`，工具放同包避免 `tool → skill` 的反向依赖（knowledge_search 是工具持有 rag 的窄接口才落在 tool 包；这里 skill 包自持有类型，方向相反）。
- **读取语义对齐内置 read**（评审后修正）：`readBounded` 4MB 字节上限（内置 read 同款守卫，超大 SKILL.md 不再全量进内存）→ `tool.Redact` 全文脱敏（内置 read 逐行 Redact，SKILL.md 是工作区不可信输入）→ 按 rune 截断 + `truncated` 标志。与内置 read 的差异：无整行预算与续读游标（`next_start_line`）——SKILL.md 是整读整用的方法论正文，无「从第 N 行续读」场景（YAGNI），不做 truncateLines 复刻。
- 构造时 `maxRunes <= 0` fail fast（防静默产出空正文）；清单转 `map[name]Skill`（D4 白名单的运行时形态）：参数 name 查 map，未命中直接 404 信封，永不拼路径——`../`、绝对路径、`real/../real` 在结构上进不了文件系统。命中读 `s.Path`（启动扫描时的绝对路径）。文件在扫描后被删（理论竞态）降级为 500 信封而非 run error（D5）。非法 JSON 参数由 observed 包装降级为 500 信封（有测试钉住）。
- 经 `tool.NewObserved(invokable, "read_skill")` 包装——P5 导出的共享事件通道，tool_call/tool_result/duration_ms 链路与内置工具、MCP 工具完全一致。
- `Names(skills)` 渲染「可用技能」段（含何时该用 read_skill 的一句引导 + `- name: description` 每行一项）；零技能返回空串。渲染函数放 skill 包而非工单写的 agent 包：agent 包不依赖 skill 包（装配时 main.go 拼 `skill.Names`），依赖方向保持 skill ← main → agent。**申报**：instruction 的实际拼接发生在 03 票（装配），本票只交付渲染能力。
- 测试 8 例：命中（含 frontmatter 原文）、未命中信封（4 个攻击性 name）、空 name 400、截断、文件被删降级、坏 JSON 参数降级、maxRunes fail-fast、Names 零技能/有技能两态。

**验证**：`go test ./internal/skill/` 12 passed，gofmt/vet 干净，覆盖率 93.4%。

## Comments

**评审记录**：初版三处偏离已修——字节上限缺失、maxRunes 未校验、正文未 Redact（均见上）；`truncateRunes` 跨包共享不提取（导出内部 seam 只为 8 行代码，判断题保留）。
