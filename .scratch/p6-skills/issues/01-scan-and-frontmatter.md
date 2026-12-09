# 01: 技能扫描与 frontmatter 解析

**Spec:** [P6 Skills](../spec.md)

**What to build:** `internal/skill` 的 `Load(dir)`：扫描 `skills/*/SKILL.md`、解析 frontmatter、构建技能清单。

**Blocked by:** —（首票）

**Status:** ready-for-agent

- [ ] `internal/skill/skill.go`：`Skill{Name, Description, Path}` 与 `Load(dir string, logger) ([]Skill, error)`——`dir` 不存在或无子目录返回空清单（nil error，零开销语义）；只认恰好一层的 `skills/<name>/SKILL.md`。
- [ ] frontmatter 自解析（D6）：文件以 `---` 行开头时取到下一个 `---` 行之间的内容，逐行解析 `name:`/`description:` 两个扁平键（值可带引号）；无 frontmatter、缺 name 或 description、name≠目录名的文件跳过 + Warn（含文件路径与原因，D5），不中断其余扫描。
- [ ] 单元测试：正常技能、无 frontmatter、缺字段、name≠目录名、目录不存在、多技能混合（断言顺序按目录名排序，保证确定性）。

## Answer

待实现

## Comments
