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

**实现**（`internal/skill/tool.go` + 测试，共 ~230 行）：

- `NewSkillTool(skills []Skill, maxRunes int)`：落点从工单写的 `tool` 包改为 `skill` 包——skill.Skill 类型已在 `internal/skill`，工具放同包避免 `tool → skill` 的反向依赖（knowledge_search 是工具持有 rag 的窄接口才落在 tool 包；这里 skill 包自持有类型，方向相反）。签名 `maxRunes` 对齐内置 read 的字符截断语义。
- 构造时把清单转成 `map[name]Skill`（D4 白名单的运行时形态）：参数 name 查 map，未命中直接 404 信封，永不拼路径——`../`、绝对路径、`real/../real` 在结构上进不了文件系统。命中读 `s.Path`（启动扫描时的绝对路径），按 rune 截断 + `truncated` 标志。文件在扫描后被删（理论竞态）降级为 500 信封而非 run error（D5）。
- 经 `tool.NewObserved(invokable, "read_skill")` 包装——P5 导出的共享事件通道，tool_call/tool_result/duration_ms 链路与内置工具、MCP 工具完全一致。
- `Names(skills)` 渲染「可用技能」段（含何时该用 read_skill 的一句引导 + `- name: description` 每行一项）；零技能返回空串，调用方拼接前判空即「不追加」。渲染函数放 skill 包而非工单写的 agent 包：agent 包不依赖 skill 包（装配时 main.go 拼 `skill.Names`），依赖方向保持 skill ← main → agent。
- 测试 6 例：命中（含 SKILL.md 原文含 frontmatter）、未命中信封（4 个攻击性 name）、空 name 400、截断、文件被删降级、Names 零技能/有技能两态。覆盖率 94.8%。

**验证**：`go test ./internal/skill/` 10 passed，gofmt/vet 干净。

## Comments
