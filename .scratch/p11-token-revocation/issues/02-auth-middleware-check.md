# 02: 验签后的吊销检查与认证指标

**Spec:** [P11 令牌吊销](../spec.md)

**What to build:** `Verifier` 暴露完整 claims，认证中间件在验签成功后查吊销（命中 401、查询失败 500），并新增 `auth_rejected_total{reason}` 计数器。

**Blocked by:** 01

**Status:** resolved

- [x] `internal/auth`：新增 `Claims{UserID string; IssuedAt time.Time; ExpiresAt time.Time}` 与 `(*Verifier).Verify(token) (Claims, error)`；`UserID` 改为调用 `Verify` 并只返回 `UserID`（行为与错误值 `ErrInvalidToken` 不变）；缺 `iat` 时 `IssuedAt` 为零值（不报错）。
- [x] `internal/auth`：`HashToken(token string) string` = 去掉首尾空白后 `sha256` 的十六进制小写。
- [x] `internal/httpx`：`Deps` 增加 `Revocations` 字段（窄接口，方法形如 `Revoked(ctx, tokenHash, userID string, issuedAt time.Time) (bool, error)`，由 `*store.Store` 满足；nil 表示未装配，跳过硬销检查并保留现有行为）。
- [x] `authMiddleware` 接收吊销依赖：`OPTIONS`/公开路径照旧跳过；无 Bearer → 401 + `reason=missing`；验签失败 → 401 + `reason=invalid`；吊销命中 → 401 + `reason=revoked`（同一文案、同一 `WWW-Authenticate`，不泄露原因）；查询错误 → HTTP 200 + `code=500` + `internal server error`，**不写 `auth_user_id`**。
- [x] `internal/telemetry`：`auth.rejected` 计数器（导出 `auth_rejected_total`），`reason` 闭集 `missing`/`invalid`/`revoked`，新增 `labelReason` 标签键；`Recorder.RecordAuthRejected(ctx, reason)` nil 安全，未知 reason 丢弃。
- [x] `cmd/server`：`store.Open` 之后立即 `PruneRevocations(ctx, now)`（失败只 `logger.Warn`，不阻止启动），并把 store 作为 `Revocations` 注入 `httpx.Deps`。
- [x] 测试：`internal/auth` 覆盖 `Verify` 的 `iat`/`exp` 解析与 `UserID` 兼容；`internal/httpx` 覆盖「吊销单个令牌 → 401 + `reason=revoked`」「未吊销 → 200」「`revoke-user` 后旧 `iat` 令牌 401、新 `iat` 令牌 200」「缺 `iat` 且存在 cutoff → 401」「查询错误 → `code=500` 且后续请求不带上身份」「`/healthz`、`/api/version` 不查吊销」；指标用例断言三种 reason。

## Answer

**auth**：`internal/auth/verifier.go` 新增 `Claims{UserID, IssuedAt, ExpiresAt}` 与 `(*Verifier).Verify`；`UserID` 改为委托 `Verify` 只取 `UserID`，错误值仍是 `ErrInvalidToken`（签名错、过期、算法不符、`sub` 缺失/超长一律折叠）。`numericDateClaim` 读 `iat`/`exp`：缺失或非法返回零值，`iat` 不报错（`exp` 已由 parser 的 `WithExpirationRequired` 强制）。`HashToken` = `sha256(strings.TrimSpace(token))` 的小写十六进制。

**中间件**：`internal/httpx/auth.go` 的 `authMiddleware(verifier, revocations, recorder)` 顺序固定为「跳过公开路径/`OPTIONS` → 取 Bearer → `Verify` → 查吊销 → 写 `auth_user_id`」。无 Bearer → 401 + `reason=missing`；验签失败 → 401 + `reason=invalid`；吊销命中 → 401 + `reason=revoked`（三者同一文案、同一 `WWW-Authenticate: Bearer`）；**吊销查询报错 → HTTP 200 + `code=500` + `internal server error`，直接 abort，不写身份**，并在服务端留一行 `logger.Warn("token revocation lookup failed", "error", err, "request_id", traceID(c))`（只记请求 ID 与错误，不记令牌原文；`authMiddleware` 因此多一个 `*slog.Logger` 参数，`NewRouter` 里现成的 logger 直接传）。新增窄接口 `httpx.RevocationChecker{Revoked(ctx, tokenHash, userID, issuedAt) (bool, error)}`，由 `*store.Store` 满足。

**装配**：`httpx.Deps.Revocations`（可选，注释写明 `cmd/server` 永远装配、nil 只用于测试与降级、生产漏装配等于吊销失效）；`cmd/server/main.go` 在 `store.Open` 之后立即 `PruneRevocations(ctx, now)`（失败只 `logger.Warn`，不阻止启动），并把 `st` 注入 `Deps`。

**指标**：`internal/telemetry` 新增 `labelReason = "reason"`、`auth.rejected`（导出 `auth_rejected_total`）、`AuthRejectReason{Missing,Invalid,Revoked}` 常量与 `recordAuthRejected`（闭集，未知值丢弃，nil 安全），`Recorder.RecordAuthRejected(ctx, reason)` 与 `RecordRateLimited` 同构。

**测试**：`internal/auth/verifier_test.go` 覆盖 `Verify` 的 `iat`/`exp` 解析、缺 `iat` 成功、`UserID` 兼容与错误值、`HashToken` 的裁剪/长度/大小写/区分性；`internal/httpx/revocation_integration_test.go` 覆盖「吊销单个令牌 → 401（同文案 + `WWW-Authenticate`）且另一用户仍 200」「`revoke-user` 后旧 `iat` 令牌 401、新 `iat` 令牌 200、无 `iat` 令牌 401」「查询错误 → `code=500` 且 handler 未执行（会话数为 0），恢复后同一令牌 200」「`/healthz`、`/api/version`、`/metrics` 不查吊销（用一个「永远已吊销且必报错」的 checker 证明；该用例装了 `Recorder`，`/metrics` 真返回 Prometheus 文本，断言不是空转）」「三种 reason 各计一次」。

**验证**：

```
$ go test ./internal/auth ./internal/httpx -count=1
ok  	eino-agent/internal/auth
ok  	eino-agent/internal/httpx

$ go test -race ./internal/httpx
ok  	eino-agent/internal/httpx
```

## Comments
