# 02: read_skill 工具与提示词注入

**Spec:** [P6 Skills](../spec.md)

**What to build:** `read_skill` 工具（白名单读取）与子 Agent instruction 的技能清单注入。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `tool.NewSkillTool(skills []skill.Skill, maxChars int)`：InvokableTool，参数 `{"name": string}`；命中清单返回对应 SKILL.md 全文（超 `maxChars` 截断，沿用内置 read 工具的截断语义）；未命中返回错误信封（`tool.EncodeError`，与内置工具一致）。参数 JSON 解析失败同样返回错误信封。
- [ ] 白名单语义（D4）：文件路径取自清单 `Path` 字段，工具参数永不拼接进路径——测试钉住「name 含 `../` 或绝对路径时必须未命中」。
- [ ] 提示词注入：`agent` 包提供把技能清单渲染成「可用技能」段的能力（一行一项：`- name: description`），追加到两个子 Agent instruction 尾部；零技能时不追加（instruction 原样）。
- [ ] 工具经 `tool.NewObserved` 包装（P5 导出的共享事件通道），tool_call/tool_result 事件链与内置工具一致。
- [ ] 单元测试：命中读取、未命中信封、截断、白名单（`../` 拒绝）、注入渲染（有技能/零技能两态）。

## Answer

待实现

## Comments
