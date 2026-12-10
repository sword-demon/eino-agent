# 01: rehype 与安全渲染器

**Spec:** [P14 Mermaid 渲染](../spec.md)

**Status:** resolved

**Blocked by:** 无

- [x] 同步捕获 Mermaid 原始源码；懒加载、流式抑制、隔离 SVG、安全锁定、队列/主题/清理。

## Answer

已接入 rehype 原始源码标记、MermaidDiagram、opaque-origin iframe 布局队列；iframe CSP 限来源且禁止连接/外部图，Blob img 展示。固定 12.4.1，流式不渲染；主题、URL、宿主与取消清理。npm build/typecheck 通过。

## Comments

评审跟进：撤回全局 null CORS，改为固定路径经典沙箱 bundle，无 CORS 扩权；显式消息 type、单任务门闩及来源/ID/theme/字符校验。队列超时/排队取消/失败恢复/伪造消息/重复 ready 与 StrictMode 回归已补，npm test 43 passed。maxEdges 仅约束 Mermaid 支持图型，不是通用消息数上限。本轮待安全复审。
