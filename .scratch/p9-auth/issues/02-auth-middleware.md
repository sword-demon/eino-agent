# 02: 认证中间件与请求用户贯穿

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 把 `auth.Verifier` 接进路由中间件，并让所有 HTTP handler 使用请求用户而不是硬编码 `DemoUserID`。

**Blocked by:** 01

**Status:** open

- [ ] `httpx.Deps` 增 `Auth *auth.Verifier`；非 nil 时在 CORS 与 rate limit 之后注册认证 middleware。
- [ ] middleware 行为：
  - 公开路径 `/healthz`、`/api/version`、`/metrics` 与方法 `OPTIONS` 直接放行；
  - 解析 `Authorization: Bearer <token>`（scheme 大小写不敏感，必须恰好两段）；
  - 失败：`WWW-Authenticate: Bearer` + HTTP 200 信封 `dto.CodeUnauthorized`，message 统一 `authentication required`，不区分缺失与不合法；
  - 成功：`c.Set(authUserKey, userID)`。
- [ ] `requestUserID(c)` helper：有认证用户用认证用户，否则回落 `conversation.DemoUserID`（保持 auth 关闭时行为不变）。
- [ ] handlers 改造：
  - `sessions.go` 四处 `conversation.DemoUserID` → `requestUserID(c)`；
  - `chat.go`、`stream.go` 的 `ChatInput`/`ResumeInput` 增加 `UserID: requestUserID(c)`；
  - `quota.go` 的 `QuotaStatus` 调用带当前用户（签名在票 03 改，本票先透传）；
  - `telemetry.go` 的 `sessionUsageTarget`、`costSummary`、`listTraces`、`traceDetail` 使用当前用户（归属逻辑见票 04）。
- [ ] 集成测试（`httptest`）：启用认证后无令牌 `/api/sessions` 返回 `code=401`；带有效令牌返回 `code=0`；`/healthz` 无令牌 200；关闭认证时行为与现状一致；非法/过期令牌 401。

## Answer

## Comments
