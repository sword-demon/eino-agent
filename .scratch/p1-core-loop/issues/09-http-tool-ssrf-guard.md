# 09: HTTP 工具与 SSRF 防护

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 主 Agent 能发起 HTTP 请求获取网页/API 文本；只允许 http/https，拒绝用户信息、回环、私有、链路本地、未指定和多播地址；DNS 解析后固定 IP 防重绑定，重定向重新校验，不使用环境代理；请求体 64KB、响应 1MB、默认 15 秒/最大 60 秒；返回状态码、部分响应头和文本；二进制只返回摘要。

**Blocked by:** 04（工作区只读工具）

**Status:** resolved

- [x] 允许的 http/https URL 返回 `status_code`、部分响应头、文本响应体；响应超过 1MB 截断并标记。
- [x] `file://`、`ftp://`、带用户信息的 URL 被拒绝。
- [x] localhost、127.0.0.1、`[::1]`、10/8、172.16/12、192.168/16、169.254/16、0.0.0.0、多播地址被拒绝；DNS 解析到这些地址也拒绝。
- [x] 重定向到被禁地址时拒绝；不使用 `HTTP_PROXY`/`HTTPS_PROXY` 环境代理。
- [x] 请求体超过 64KB、超时超过 60 秒被拒绝或截断；默认超时 15 秒。
- [x] 二进制响应（非文本 Content-Type）只返回摘要，不把原始字节放进上下文。
- [x] 单元测试覆盖 URL 与地址分类；集成测试用注入的 resolver/dialer 验证允许路径与拒绝路径，不访问真实网络。
- [x] 工具结果脱敏、截断；`tool_result` 事件包含状态码与耗时。

## Answer

实现并验证完成：

- `f476863 feat: add SSRF-guarded HTTP tool` 新增 `internal/tool/http.go`：仅允许 http/https，拒绝用户信息、回环/私有/链路本地/未指定/多播地址，DNS 解析后固定 IP，重定向重新校验，禁用环境代理；请求体 64KB、响应 1MB、默认 15 秒且上限 60 秒，二进制响应只返回摘要。
- `3a7117a fix: harden HTTP redirects and credential redaction` 加固跨域重定向头处理、HTTPS 降级拒绝与凭据脱敏。
- URL/地址分类与允许/拒绝路径由 `internal/tool/http_test.go`、`internal/tool/redact_test.go` 覆盖，使用注入的 resolver/dialer，不访问真实网络。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
