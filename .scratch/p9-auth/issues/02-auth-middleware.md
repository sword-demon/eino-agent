# 02: 认证中间件与请求用户贯穿

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 把 `auth.Verifier` 接进路由中间件，并让所有 HTTP handler 使用请求用户而不是硬编码 `DemoUserID`。

**Blocked by:** 01

**Status:** resolved

- [x] `httpx.Deps` 增 `Auth *auth.Verifier`；非 nil 时在 CORS 与 rate limit 之后注册认证 middleware。
- [x] middleware 行为：
  - 公开路径 `/healthz`、`/api/version`、`/metrics` 与方法 `OPTIONS` 直接放行；
  - 解析 `Authorization: Bearer <token>`（scheme 大小写不敏感，必须恰好两段）；
  - 失败：`WWW-Authenticate: Bearer` + HTTP 200 信封 `dto.CodeUnauthorized`，message 统一 `authentication required`，不区分缺失与不合法；
  - 成功：`c.Set(authUserKey, userID)`。
- [x] `requestUserID(c)` helper：有认证用户用认证用户，否则回落 `conversation.DemoUserID`（保持 auth 关闭时行为不变）。
- [x] handlers 改造：
  - `sessions.go` 四处 `conversation.DemoUserID` → `requestUserID(c)`；
  - `chat.go`、`stream.go` 的 `ChatInput`/`ResumeInput` 增加 `UserID: requestUserID(c)`；
  - `telemetry.go` 的 `sessionUsageTarget` 使用当前用户；`costSummary`/`listTraces`/`traceDetail` 的归属逻辑顺延到票 04；
  - `quota.go` 的 `QuotaStatus` 签名与调用顺延到票 03（本票不改，避免半改状态）。
- [x] `cmd/server/main.go`：`auth.enabled` 时构造 `auth.Verifier` 并注入 `Deps.Auth`，日志记录公开路径。
- [x] 集成测试（`httptest`）：启用认证后无令牌 `/api/sessions` 返回 `code=401`；带有效令牌返回 `code=0`；`/healthz`、`/api/version` 无令牌可访问；非法/过期/错密钥令牌 401；用户 B 看不到用户 A 的会话且单查返回 403；关闭认证时回落 demo-user。

## Answer

认证中间件放在 CORS 与 rate limit 之后：预检不会因为没有令牌被拦，未认证流量也照样吃 IP 限流。失败响应使用项目信封惯例（HTTP 200 + `code=401`），四种失败原因折叠成同一句话，只额外带 `WWW-Authenticate: Bearer`。

身份只进 gin context（`authUserKey`），由 `requestUserID(c)` 统一读取；auth 关闭时回落 `conversation.DemoUserID`，因此既有测试与 e2e 无需改动。

测试新增 `auth_integration_test.go` 三组：无令牌/非法/过期/错密钥 401 与公开路径放行；A 的令牌创建会话后被 `sessions.user_id` 记录为 `user-a`，B 的列表为空、单查 403；关闭认证时会话仍归 `demo-user`。

`go test ./...` 731 passed；`go vet` 干净。

## Comments
