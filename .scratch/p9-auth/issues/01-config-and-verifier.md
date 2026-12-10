# 01: auth 配置与 JWT 校验器

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** `auth` 配置段、环境变量覆盖与校验，以及独立的 HS256 令牌校验器。

**Blocked by:** 无

**Status:** open

- [ ] `internal/config`：`Config` 增 `Auth AuthConfig`（`auth.enabled`、`auth.jwt_secret`），默认值 `false` / 空；`AUTH_ENABLED`、`AUTH_JWT_SECRET` env 覆盖；`Validate` 在启用时要求密钥非空且 ≥32 字节，错误信息点名 `AUTH_JWT_SECRET`。
- [ ] `internal/auth`（新包）：`NewVerifier(secret string) (*Verifier, error)` 与 `(*Verifier).UserID(token string) (string, error)`。
  - 固定 `jwt.WithValidMethods([]string{"HS256"})`、`jwt.WithExpirationRequired()`；
  - `sub` 去空格后非空、长度 ≤256，返回该值作为用户 ID；
  - 密钥短于 32 字节返回错误（与 config 校验一致，防御性重复）。
- [ ] 单元测试：有效令牌、错误密钥、过期、`alg=none`、缺 `exp`、缺 `sub`、超长 `sub`、短密钥构造失败。
- [ ] 依赖：`go get github.com/golang-jwt/jwt/v5@v5.3.1`（已在模块缓存，只需从 indirect 提升为 direct）。
- [ ] `go test ./internal/config ./internal/auth` 通过。

## Answer

## Comments
