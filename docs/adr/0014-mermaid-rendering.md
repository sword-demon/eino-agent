# Mermaid 以同步识别与隔离异步布局落地

P14 后续实现 supersedes ADR-0013 D4 中「Mermaid 延期」这一范围决定，旧 ADR 保留历史语义。完整工具时间线与 usage/成本面板继续延期。

## Considered Options

- **固定 mermaid 12.4.1 懒加载 vs 首屏导入**：仅遇到已完成图块时加载；Node 22.22.2 门槛不变（D1）。
- **rehype 同步捕获 vs 管线内异步布局**：在 highlight 前保存原始源码并标记 pre，highlight 的 plainText 排除 mermaid，普通代码/GFM 不变（D2）。
- **流完成后绘制 vs 每个 delta 布局**：显式 streaming prop 由 live 时间线传递，未闭合围栏与已闭合的流中图块都只显示源码（D3）。
- **隔离 iframe + Blob img vs 内联 SVG**：Mermaid 在最终净化前创建临时 DOM，故布局使用 allow-scripts 而无 allow-same-origin 的沙箱；结果只作为图片，不调用 bindFunctions（D4）。
- **应用串行队列 vs 各组件独立 initialize**：主题初始化与公共 render 属同一任务，独立宿主/唯一 ID，避免全局主题串扰（D5）。
- **安全锁定与资源限制 vs 接受图内配置**：strict、htmlLabels=false、默认 secure 项保留，禁止模型的配置指令/frontmatter；20000 字符、Mermaid 支持图型的 maxEdges=200，非跨图型统一上限、15 秒超时（D4、D6）。
- **真实浏览器夹具 vs 只 mock 布局**：jsdom 覆盖状态与生命周期，浏览器另验布局、中文、双主题、攻击与宿主清理，不调用模型（D7）。

## Consequences

- **隔离边界**：iframe 不能读应用 DOM/令牌；CSP 限定经典脚本来源、关闭网络连接与外部图片，应用只接收该窗口的结果。
- **生命周期**：props/主题变化与卸载 abort 任务，旧结果不提交，宿主和 Blob URL 清理；多实例 ID 不复用。
- **可读性**：沿用工具式边框与深青配色，图片有 alt、源码可展开，错误时中文提示并保留源码；宽图横向滚动。
- **限制**：禁用图内交互与配置；复杂图仍可能消耗布局 CPU，超时不能抢占同步 JavaScript；生产部署仍不在本阶段。
