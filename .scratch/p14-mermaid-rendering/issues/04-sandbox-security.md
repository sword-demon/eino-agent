# 04: 沙箱资源权限与协议修复

**Spec:** [P14](../spec.md)

**Status:** resolved

**Blocked by:** 无

- [x] 删除全局 Origin:null 与任意 localhost 来源放行，保留 Vite 默认 CORS。
- [x] 仅固定 /mermaid-sandbox.js 公开经典脚本 bundle，不开放任意源码或代理 API CORS。
- [x] 显式消息 type、父 ready 一次、窗口/ID 校验、子单任务门闩、输入枚举与字符上限。
- [x] 补超时/排队取消/失败恢复/伪造消息/重复任务与 StrictMode 清理直接测试。
- [x] 真实浏览器验证中文图正常，任意 opaque iframe 读取固定 API 夹具与非必要源码失败。
- [x] audit-2 安全复审确认无阻塞问题，可交付，置 resolved。

## Answer

实现采用 Vite 构建单文件 IIFE：开发中间件只服务固定路径 /mermaid-sandbox.js，build 同时输出该静态资产。iframe 用经典 script 加载，无需任何 null-origin CORS；该 bundle 的代码公开可接受，不含应用 API 或令牌。全站 CORS 回到 Vite 默认。

真实浏览器：中文 flowchart/sequence 与同源码双图加载正常；错误/图内配置回退。任意 sandbox=allow-scripts srcdoc iframe 的 fetch 对 /api/sessions、/healthz、/metrics、/src/App.tsx、/@fs/.../web/src/App.tsx 均 readable=false；同源 curl 能读到固定 audit_fixture:private-placeholder，证明 API 夹具真实运行而非连接失败。未读取 .env，未调用模型。应用 attack=0、inline SVG=0、临时宿主=0。

npm test 8 文件/43 用例通过；独立 bundle 会延迟加载约 5.4 MB 非压缩脚本，这是用少量构建逻辑换取不扩张 CORS 权限的代价。复杂同步布局 CPU 仍不可被 timer 抢占。maxEdges=200 不等价于跨图型的统一复杂度上限。

**audit-2 独立复审**：结论「无阻塞问题，可交付」，B1 关闭。真实浏览器中任意 opaque-origin iframe 对代理 API、健康/指标及应用源码均 readable=false，同源固定 API 对照返回 private-placeholder；dev 中文 flowchart/sequence 成功，build + preview 沙箱 origin=null 返回合法 SVG 23988 字节。真实引擎「语法错误 → 合法图」后续任务成功、宿主清理为 0；重复任务仅执行首个。攻击标记、应用内联 SVG、残留宿主均为 0。独立 npm build 通过、8 文件/43 用例通过；复审未重复全量 Go 门槛。浏览器、dev/preview 与无模型 API 夹具均已清理，未读取真实 .env、未调用模型。

## Comments

修复与 audit-2 安全复审均已完成；本次仅文档收尾，不修改代码、不提交。
