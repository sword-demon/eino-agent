# P14 Mermaid 渲染

Status: resolved

## Problem Statement

报告已有 mermaid 围栏，但前端只展示源码；模型输出不可信，不能把生成的 SVG 直接插入应用 DOM。

## Solution

rehype 在高亮前同步捕获源码；独立组件在流完成后懒加载 Mermaid，异步生成隔离的 SVG 图片，保留源码与失败回退。

## User Stories

- 阅读报告时直接查看中文流程图、时序图，也能展开原始源码。
- 流式输出不逐片布局；错误图不会破坏消息与普通代码显示。

## Decisions

- D1 固定 mermaid 12.4.1，动态 import，Node 门槛不变。
- D2 rehype 同步识别 pre > code.language-mermaid，highlight plainText 排除 mermaid；普通代码不变。
- D3 显式 streaming 状态期间只展示源码，完成后才渲染。
- D4 Blob SVG URL + img，不内联 SVG、不调用 bindFunctions；strict、安全配置锁定、独立临时宿主 finally 清理，真实浏览器检查临时 DOM 风险，必要时隔离宿主。
- D5 initialize(theme) + 公共 render 在同一队列，唯一 ID，过期结果不提交；主题变化重绘、URL 卸载/替换时撤销。
- D6 maxTextSize/maxEdges 限制，错误中文提示 + 源码，样式沿用已有边框/深青、宽图可横向滚动。
- D7 浏览器用固定历史夹具，不调用模型；不改 Go、CI、Docker 或旧 scratch。

## Acceptance

- [x] rehype 接入、懒加载异步安全渲染、流式源码、主题更新与生命周期清理。
- [x] 管线、普通代码/GFM、失败/导入失败、竞态、主题、卸载、多实例、安全测试。
- [x] 真实浏览器验证中文 flowchart/sequence、错误、主题、安全输入与临时节点清理，截图留档。
- [x] npm ci/build/test 与 Go build/vet/test/coverage 通过；README/GLOSSARY/ADR0014 同步。

## Out of Scope

完整工具时间线、usage/成本面板、图编辑器、生产部署、真实模型 e2e。

## Answer

已完成 Mermaid 隔离渲染、测试、文档与真实浏览器验证。最终 npm test 为 8 文件 / 43 个用例通过，Go 门槛和覆盖率通过。audit-2 安全复审结论为「无阻塞问题，可交付」：独立浏览器确认 dev/preview 合法图可渲染，任意 opaque-origin iframe 不能读取代理 API 与应用源码；同源固定 API 对照成功。保留 P10–P13 工作区，未提交。
