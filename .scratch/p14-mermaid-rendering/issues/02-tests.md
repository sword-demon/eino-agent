# 02: 组件测试与浏览器验证

**Spec:** [P14 Mermaid 渲染](../spec.md)

**Status:** resolved

**Blocked by:** 01

- [x] 覆盖真实 Markdown 管线、生命周期/错误与安全；真实浏览器固定夹具验证并截图。

## Answer

新增 11 个测试，npm test 共 8 文件/40 用例通过。真实 agent-browser：中文 flowchart/sequence、重复图、错误图、恶意 init/HTML/click、主题切换；4 张图片加载成功、2 个错误回退，attack=0，宿主=0，应用内联 SVG=0，输出不含 foreignObject/onerror/javascript。截图 assets/light.png、dark.png；固定夹具 browser-fixture.html 不接生产 API。

## Comments

评审跟进：撤回全局 null CORS，改为固定路径经典沙箱 bundle，无 CORS 扩权；显式消息 type、单任务门闩及来源/ID/theme/字符校验。队列超时/排队取消/失败恢复/伪造消息/重复 ready 与 StrictMode 回归已补，npm test 43 passed。maxEdges 仅约束 Mermaid 支持图型，不是通用消息数上限。安全复审通过可交付。

用户补充：新增 `MermaidDiagram.test.tsx`，17 个直接测试 `MermaidDiagram` 组件的用例，覆盖正常渲染管线（流式 → 完成后触发、img 展示）、普通代码块不受影响（rehype 插件不处理非 mermaid 节点）、错误回退（中文提示 + 源码可见、无 img）、竞态保护（过期任务晚返回不覆盖当前状态）、主题切换（深浅色重绘并撤销旧 URL）、卸载清理（abort signal + revokeObjectURL）以及安全边界（SVG 不内联 DOM、事件属性不执行、无原始 iframe 创建、img 有 alt）。npm test 共 **9 文件 / 60 用例**全绿。
