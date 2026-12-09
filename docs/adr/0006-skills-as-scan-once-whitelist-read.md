# Skills 启动扫描一次，白名单按需读取

P6 的 Skills 接入（`internal/skill`）把工作区 `skills/<name>/SKILL.md`（Claude Code 同款格式，D1）作为**程序性知识**注入子 Agent：启动扫描一次构建清单，清单（name + description）常驻子 Agent 提示词，正文由 `read_skill` 工具按需读取——与 P5 MCP（确定性工具扩展）互补，一个扩能力、一个扩方法论。frontmatter 的 `name` 必须与目录名一致（防「目录 foo 里声明 name bar」的错位，D1），违规文件跳过 + Warn。

## Considered Options

- **gopkg.in/yaml.v3 解析 frontmatter**：标准 YAML 支持嵌套/列表/锚点，但本项目只约定 `name`/`description` 两个扁平字段，格式由自己定义——两个键不值得一个依赖（D6）。自解析（`---` 围栏内逐行 `strings.Cut`）约 30 行，格式不符按失败隔离跳过（D5）。
- **技能正文语义检索/自动注入相关技能**：那是把 P4 RAG 再造一遍；上下文预算的解法是「清单常驻 + 模型看 description 自己决定读不读」（D3），不加检索层。
- **运行时路径拼接 + 校验拦截**（对模型给的 name 做 filepath.Clean 后拼路径再校验不越界）：校验永远可能漏（URL 编码、符号链接、平台差异）。裁决为白名单 map：`read_skill` 只接受命中启动扫描清单的 name，文件路径取自清单 `Path` 字段，模型输入在结构上进不了文件系统（D4）——穿越不是被拦截的，是不可能的。
- **文件 watcher 热更新**：与 MCP server 列表同一生命周期哲学（D2）——改技能 = 重启服务，重启成本低于 watcher 的事件去重与跨平台差异。
- **主 Agent 持有 read_skill**：与 knowledge_search/MCP 同层，只有子 Agent 持有；主 Agent 经子 Agent 间接使用。

## Consequences

- **上下文成本固定**：提示词只多 `N × (name + description)` 一行一项；技能正文再多也不进上下文，除非模型主动调用 read_skill。
- **坏文件不阻塞**：frontmatter 解析失败、name≠目录名、文件不可读都只 Warn 跳过；无 skills/ 目录 = 特性关闭（无工具、无提示词段、端点 404），零开销。
- **读取语义对齐内置 read**：4MB 字节上限 + `tool.Redact` 脱敏 + rune 截断（`truncated` 标志）；无整行预算与续读游标——SKILL.md 是整读整用的方法论正文，无「从第 N 行续读」场景。
- **SKILL.md 之外的 frontmatter 字段（allowed-tools、model 等）被忽略**：只认 name/description，Claude Code 技能文件的其余字段不影响本项目的行为。
