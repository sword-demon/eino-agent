# P11 令牌吊销

Status: resolved

## Problem Statement

P9 把服务做成只校验令牌的资源服务器，并把「令牌吊销/黑名单」明确留在 Out of Scope（p9 spec:54、ADR-0009:17「签发、轮换、吊销都由外部负责」）。现在这成了实际缺口：

1. **泄漏的令牌在 `exp` 前无法作废**：HMAC 共享密钥签出的令牌一旦流出，只能等过期或换密钥（而换密钥要重启并让所有客户端换令牌）。
2. **没有「辞退某人」的入口**：用户离开后其令牌仍在有效期内，能继续读写自己的会话、烧配额。
3. **验收/演练无法证明吊销生效**：现有链路只有 200/401 两种，无法区分「过期」「签名错」与「已吊销」，运维没有可观察证据。

## Solution

在同一个 SQLite 库里加两张吊销表，验签之后查一次，命令行工具负责写入：

- **存储**（`internal/store`）：`revoked_tokens`（`token_hash` 主键 = 令牌原文的 SHA-256 十六进制，带 `user_id`、`expires_at`、`revoked_at`）与 `user_revocations`（`user_id` 主键 + `revoked_before`）。前者吊销单个令牌，后者按签发时间作废某用户的全部旧令牌。
- **校验**（`internal/auth` + `internal/httpx`）：`Verifier.Verify` 返回 `Claims{UserID, IssuedAt, ExpiresAt}`（保留 `UserID` 兼容），`auth.HashToken` 算哈希；认证中间件在验签成功后、写 gin context 之前查吊销。命中即 401（与无效令牌同一文案，不泄露原因）；**查询失败返回 500 而不是放行**。
- **入口**（`cmd/tokenctl`）：`revoke-token <token>`、`revoke-user <sub>`、`list`、`prune`，直接读写服务用的同一个 SQLite；不新增 HTTP 管理端点、不引入管理员角色。
- **可观测**：`auth_rejected_total{reason}`，`reason` 只取 `missing` / `invalid` / `revoked`，让「吊销是否生效」在 `/metrics` 上可见。

## User Stories

1. 作为运维者，令牌泄漏时我能在主机上一条命令把它作废，不必换密钥、不必重启服务。
2. 作为运维者，某人离职时我按 `sub` 把他的旧令牌一次性作废，而他之后新签发的令牌照常可用。
3. 作为运维者，我能从 `auth_rejected_total{reason="revoked"}` 确认吊销真的生效，而不是只看到 401。
4. 作为部署者，我打开认证后，吊销记录与业务数据在同一个 SQLite 里，没有第二套存储要备份。
5. 作为代码学习者，我希望「验签 → 查吊销 → 写身份」三步在中间件里顺序可见，吊销判定只在一处。

## Decisions

- **D1 入口是本地 CLI，不开 HTTP 管理面**：服务没有角色体系，任何新增的管理端点都得再造一套凭据与授权语义，且会成为新的提权面。吊销是运维动作，`cmd/tokenctl` 直接读写同一个 SQLite 最省事；代价是必须能在主机上执行。
- **D2 两种粒度：令牌哈希黑名单 + 用户级签发时间 cutoff**：黑名单按 `sha256(token)` 建，不依赖 `jti`（现有令牌与 `scripts/jwt.sh` 都没有 `jti`），也不存令牌原文。用户级 cutoff 比较 `iat`：`iat` 早于 cutoff 即拒；**缺少 `iat` 的令牌一律视为已吊销**（无法证明是吊销之后签发的）。
- **D3 两张表与业务库同库**：`revoked_tokens(token_hash PK, user_id, expires_at, revoked_at)`、`user_revocations(user_id PK, revoked_before, revoked_at)`，加入 `AutoMigrate`；索引 `user_id`。黑名单行带 `expires_at` 以便回收；用户 cutoff 一行一用户、永久保留。
- **D4 检查点在验签之后、写身份之前，失败即拒绝**：中间件先 `Verify`（HS256 + `exp` + `sub`），再查吊销，最后 `c.Set(authUserID)`。吊销查询出错返回 HTTP 200 + `code=500`（`internal server error`），**不 fail open**——放行等于吊销失效；也不返回 401，避免把「库坏了」伪装成「令牌无效」。401 统一文案与 `WWW-Authenticate: Bearer` 保持不变，不区分「无效」与「已吊销」。
- **D5 秒级 cutoff 语义**：`revoked_before` 截断到秒（UTC），判定为 `iat < revoked_before`。同一秒内签发的令牌视为未吊销——这是运维脚本与 e2e 可确定复现的必要代价，文档写明。
- **D6 `auth.rejected{reason}` 闭集**：`missing`（无 Bearer 头）、`invalid`（解析/验签失败）、`revoked`（吊销命中）。沿用 `rate_limit.rejected` 的写法：常量定义在 `telemetry`，未知值丢弃不导出，`Recorder` nil 安全；`reason` 是新增的低基数标签键。
- **D7 CLI 的 `exp` 只用于清理**：`revoke-token` 从令牌载荷读 `exp`（不验签，缺失时要求 `--expires`）——吊销判定只看哈希，`exp` 只决定这行何时可以被删除，因此不影响安全性；`revoke-user` 默认 `--at now`，支持补录更早的时间点。
- **D8 清理无后台 goroutine**：服务启动时 `prune` 一次，CLI 每次写入后 `prune` 一次，删除 `expires_at < now` 的黑名单行。吊销表只由 CLI 写，没有持续写入压力；不为此新增常驻任务。
- **D9 明确不做**：跨副本共享/分布式吊销缓存、按 `jti` 精确吊销、`iss`/`aud` 校验、密钥轮换与 JWKS、吊销的 HTTP API、按角色授权。

## Acceptance

- [x] `internal/store`：两张表（含 `AutoMigrate` 与索引）、`RevokeToken` / `RevokeUserBefore` / `Revoked` / `PruneRevocations`，语义覆盖「命中/未命中」「cutoff 与 `iat` 的边界」「无 `iat` 视为吊销」「upsert 幂等」。
- [x] `internal/auth`：`Verify` 返回 `Claims`（`sub`/`exp`/`iat`），`UserID` 行为不变；`HashToken`；过期、`alg=none`、缺 `exp`/`sub` 仍拒绝。
- [x] `internal/httpx`：认证中间件在验签后查吊销；命中 401；查询错误 500 且不写身份；`Deps` 增加可选吊销依赖，`cmd/server` 装配；`auth_rejected_total{reason}` 三个原因各计一次。
- [x] `cmd/tokenctl`：`revoke-token` / `revoke-user` / `list` / `prune` 四个子命令，缺参或非法时间以非零退出并给出 `usage:` 提示；与 `config.Load()` 共用 `SQLITE_PATH`。
- [x] 测试：store、auth、httpx 三层单测/集成测试；`go build ./...`、`go vet ./...`、`go test ./...`、`./scripts/coverage.sh` 通过。
- [x] `./scripts/e2e.sh`：新增场景 L（独立实例，`PORT + 4`），`tokenctl` 吊销单个令牌后同一令牌 401、另一用户仍 200；`revoke-user` 后旧令牌 401、新铸令牌 200；`auth_rejected_total{reason="revoked"}` 计数正确；A–K 不回归。
- [x] 文档：README 鉴权小节（吊销机制与 `tokenctl` 用法）、已知限制、自动化脚本、P1 收账；`GLOSSARY.md` 新增「吊销（Revocation）」并修订「认证」表述；`docs/adr/0011-token-revocation.md`；`config.yaml` / `.env.example` 若有新配置项同步（本阶段预计无新增配置）。

## Out of Scope

- 跨副本/分布式吊销（共享缓存、Redis），仍为单库单实例
- 按 `jti` 精确吊销、令牌元数据查询接口
- `iss`/`aud` 校验、密钥轮换、JWKS
- 吊销的 HTTP 管理端点与按角色的管理权限
- 前端登出与令牌管理
