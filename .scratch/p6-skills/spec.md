# P6 Skills：程序性知识注入

Status: ready-for-agent

## Problem Statement

P5 之后 Agent 的**确定性能力**可以通过 MCP 无限扩展，但**程序性知识**——「做某类任务时应该按什么步骤、注意什么坑」——还没有入口。原项目清单里的 Skills（Claude Code 同款机制）正是为此准备：在工作区放 `SKILL.md`（frontmatter 声明 name 与 description），Agent 启动时知道有哪些技能可用，需要时读入正文并按其指导工作。典型用途：「分析 Go 仓库时先看 go.mod 再看 main」「写 ADR 时用这个模板」。

要解决三件具体的事：

1. **扫描**：服务启动时扫描工作区下 `skills/*/SKILL.md`，解析 frontmatter（name、description），构建技能清单；name 必须与目录名一致、frontmatter 必须可解析，违规文件跳过 + Warn（不阻塞启动）。
2. **注入与发现**：技能清单（name + description）注入两个子 Agent 的系统提示词，模型由此知道「有哪些技能、什么时候该用」；正文不预载——上下文只装得下清单，装不下所有技能全文。
3. **按需读取**：新增 `read_skill` 只读工具（进两个子 Agent 工具集），按 name 返回对应 SKILL.md 正文；name 必须命中已扫描清单（白名单语义），杜绝路径穿越与任意文件读取。

## Solution

新增 `internal/skill` 深模块（与 internal/mcp 同构：扫描 → 清单 → 桥接）：

- **扫描与解析**：`Load(dir)` 扫 `skills/*/SKILL.md`，解析 YAML frontmatter（`---` 围栏内的 `name`/`description` 两字段，stdlib 级最小解析，不引 YAML 库——只有两个扁平字段）；`Skill{Name, Description, Path}`。目录缺失或为空 = 特性关闭，零开销。
- **提示词注入**：清单渲染成「可用技能」段追加到子 Agent instruction（name + description 一行一项）；零技能时不追加。
- **read_skill 工具**：`tool.NewSkillTool(skills)`，参数 `{"name": "..."}`，未命中清单返回错误信封（与内置工具一致）；命中返回 SKILL.md 全文（上限复用 `read_max_chars`）。
- **状态端点**：`GET /api/skills` 返回已加载技能清单（name/description），零技能时 404 不挂载（照 MCP/RAG 惯例）。

## User Stories

1. 作为代码学习者，我希望在 `workspace/skills/go-review/SKILL.md` 写一份评审方法论，重启后子 Agent 就知道「有 go-review 这个技能、什么时候用它」，以便不写一行 Go 代码就教 Agent 做事。
2. 作为代码学习者，我希望技能正文只在模型需要时通过 `read_skill` 读入，以便上下文窗口不被几十个技能全文占满。
3. 作为代码学习者，我希望写坏的 SKILL.md（frontmatter 解析失败、name 与目录不一致）只被跳过并记 Warn，以便一个坏文件不拖垮服务。
4. 作为代码学习者，我希望 `GET /api/skills` 能看到服务加载了哪些技能，以便排查「模型为什么没用那个技能」。

## Decisions

- **D1 Claude Code 格式**：`skills/<name>/SKILL.md` + YAML frontmatter（name/description），与 Claude Code 的 SKILL.md 同构——用户已有的技能文件可直接复用；name 必须等于目录名（防「目录 foo 里声明 name bar」的错位）。
- **D2 启动扫描、不热更新**：技能清单随服务启动构建一次；改技能 = 重启（与 MCP server 列表同一生命周期哲学，YAGNI）。工作区切换不做重扫（技能目录锚定服务配置的工作区根）。
- **D3 正文按需读取、清单常驻提示词**：提示词只注入 name+description 清单；`read_skill` 是唯一的正文入口。不加「自动注入相关技能正文」的语义检索（那是把 RAG 再造一遍，YAGNI——模型看描述自己决定读不读）。
- **D4 白名单读取**：`read_skill` 只接受命中已扫描清单的 name，路径由清单提供，参数永不拼接进文件路径——路径穿越在结构上不可能，而非靠校验拦截。
- **D5 失败隔离 = 跳过 + Warn**：单个 SKILL.md 解析失败只跳过该技能并记 Warn，服务照常启动；与 MCP server 连接失败同一原则。
- **D6 frontmatter 自解析**：只解析 `---` 围栏内扁平的 `name:`/`description:` 两个键，不引 gopkg.in/yaml.v3——技能文件格式由本项目约定，两个扁平字段不值得一个依赖；格式不符按 D5 跳过。

## Acceptance

- [ ] `internal/skill`：`Load(dir)` 扫描 `skills/*/SKILL.md`，frontmatter 解析（name/description）；name≠目录名、缺 frontmatter、缺字段的文件跳过 + Warn；目录不存在返回空清单不报错。
- [ ] `read_skill` 工具：进两个子 Agent 工具集；命中清单返回 SKILL.md 全文（受 `read_max_chars` 上限）；未命中返回错误信封；工具经 observed 包装出 tool_call/tool_result 事件。
- [ ] 提示词注入：子 Agent instruction 含「可用技能」清单（name + description）；零技能时不追加、不挂工具与端点（零开销）。
- [ ] `GET /api/skills`：`{name, description}[]`；零技能 404 不挂载。
- [ ] 集成测试：扫描（正常/坏文件混合）、工具读取（命中/未命中/超长截断）、提示词注入、端点信封。
- [ ] `go test ./...`、`go vet` 通过；`internal/skill` 覆盖率 ≥80%。
- [ ] e2e（真实 Key）：临时工作区放一个技能（如 `add-practice`，内容是算加法的固定步骤），对话让子 Agent 使用该技能 → 流里出现 `read_skill` 的 tool_call/tool_result → 回答遵循技能正文。
- [ ] README「P1 不包含」移除 Skills；GLOSSARY 补 Skill 词条；ADR-0006 记录 D1/D3/D4/D6。

## Out of Scope

- 技能热更新 / 文件 watcher（D2）
- 技能正文的语义检索或自动注入（D3）
- 技能参数化/模板变量、技能间引用
- Claude Code 的 allowed-tools、model 等其余 frontmatter 字段（只认 name/description）
- 主 Agent 持有 read_skill（与 knowledge_search/MCP 同层，只有子 Agent 持有）
