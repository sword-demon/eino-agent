# 01: 技能扫描与 frontmatter 解析

**Spec:** [P6 Skills](../spec.md)

**What to build:** `internal/skill` 的 `Load(dir)`：扫描 `skills/*/SKILL.md`、解析 frontmatter、构建技能清单。

**Blocked by:** —（首票）

**Status:** resolved

- [x] `internal/skill/skill.go`：`Skill{Name, Description, Path}` 与 `Load(dir string, logger) ([]Skill, error)`——`dir` 不存在或无子目录返回空清单（nil error，零开销语义）；只认恰好一层的 `skills/<name>/SKILL.md`。
- [x] frontmatter 自解析（D6）：文件以 `---` 行开头时取到下一个 `---` 行之间的内容，逐行解析 `name:`/`description:` 两个扁平键（值可带引号）；无 frontmatter、缺 name 或 description、name≠目录名的文件跳过 + Warn（含文件路径与原因，D5），不中断其余扫描。
- [x] 单元测试：正常技能、无 frontmatter、缺字段、name≠目录名、目录不存在、多技能混合（断言顺序按目录名排序，保证确定性）。

## Answer

**实现**（`internal/skill/skill.go` + 测试，共 ~170 行）：

- `Skill{Name, Description, Path}`：Path 是文件的绝对位置，交给读取方直接使用、永不由用户输入派生（D4 的结构基础）。
- `Load(dir, logger)`：`os.ReadDir` 只认一层的目录条目，逐个读 `<dir>/<name>/SKILL.md`；目录不存在返回 `(nil, nil)`（零开销语义）；SKILL.md 不可读只 Warn 跳过（区分「没有 SKILL.md」的正常跳过与「读了但出错」的异常跳过）；结果按 name 排序，提示词与测试顺序确定。
- `parseFrontmatter`（D6 自解析）：首行 `---` 开栅、找到下一个 `---` 闭栅；围栏内逐行 `strings.Cut(":")` 只认 `name`/`description` 两键，值剥引号；name/description 任一为空、栅未闭合、name≠目录名（D1）都报错，由 Load 统一 Warn 跳过。不引 YAML 库——两个扁平键不值得依赖。
- 测试 4 例：混合有效性（4 坏 1 好，只有好的活下来且字段/路径正确）、按名排序、目录不存在返回 nil、顶层散文件/无 SKILL.md 目录/嵌套一层 SKILL.md 都不算技能。

**验证**：`go test ./internal/skill/` 4 passed，gofmt/vet 干净。

## Comments
