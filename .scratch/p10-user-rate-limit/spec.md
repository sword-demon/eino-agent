# P10 按用户限流

Status: resolved

## Problem Statement

P9 把身份贯穿到会话、配额与遥测，但把「按用户限流」留在了 Out of Scope（p9-auth/spec.md 最后一条），README :71 与 :244 仍写着限流「按客户端 IP」。当前限流层有四个具体缺口：

1. **维度错位**：桶的 key 是 TCP 对端 IP（`ratelimit.go:134`）。开启认证后，同一 NAT/出口 IP 后的多个用户共享 20 rps 的桶互相拖累；反过来，单个用户换 IP 就能把额度放大。
2. **瞬时刷量没有用户边界**：配额只在回合启动时按累计预算拦截，挡不住一个合法用户以 20 rps 连续发起高成本回合。
3. **限流不可观测**：被限流的响应 HTTP 状态是 200（信封惯例），`http_requests_total` 里记为 `status="200"`，没有任何计数器能区分「谁被限」以及被哪一层限。
4. **限流早于认证**：`router.go:112-117` 的装配顺序是限流 → 认证，限流层此刻拿不到 `auth_user_id`，要按用户分桶必须调序或在桶内另取身份。

## Solution

保留 IP 桶作为防滥用外层，在其后追加**用户桶**，两层独立计桶：

- **顺序不重排**：`CORS → IP 桶 → 认证 → 用户桶 → handler`。未认证流量仍由 IP 桶兜底（ADR-0009 D4 不变），认证失败的请求在用户桶之前被 401 拦下，不会污染用户桶。
- **用户维度 key 是 JWT `sub`**：认证打开时，用户桶只对携带身份的请求生效；公开路由（`/healthz`、`/api/version`、`/metrics`）与 `OPTIONS` 预检不建桶，**不回落** `demo-user`（否则所有未认证流量会挤进同一个用户桶）。
- **配置**：`rate_limit.user_rps` / `rate_limit.user_burst`，0 表示按字段继承 `rps` / `burst`；`rate_limit.enabled=true` 时负值启动失败（关闭时惰性）；认证关闭时这两项不生效。环境变量 `RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST`。
- **可观测**：新增 `rate_limit_rejected_total{scope="ip"|"user"}`，与既有 `quota_rejected_total{scope}` 同构，`scope` 是低基数白名单内已有的标签键。

一个启用认证的请求正常消耗两个令牌：IP 桶一个、自己的用户桶一个；任一层拒绝即返回现有 429 信封（HTTP 200 + `code=429` + `Retry-After`）。

## User Stories

1. 作为部署者，我打开 `AUTH_ENABLED=true` 后，每个用户有独立的速率上限：用户 A 刷满自己的桶，用户 B 的请求照常通过。
2. 作为与小组成员共享出口 IP 的用户，我不再因为别人的流量被整段限流——前提是每人有自己的令牌。
3. 作为运维者，我能从 `rate_limit_rejected_total{scope}` 判断拒绝来自 IP 层还是用户层，不用猜。
4. 作为代码学习者，我希望「取用户身份」「计桶」「拒绝响应」各只有一处，能顺着 `router.go` 的装配顺序读完两层限流。
5. 作为单用户本地使用者，我不配置任何新字段时，行为与 P9 完全一致。

## Decisions

- **D1 两层限流，不重排中间件**：把认证提到限流之前会让未认证流量绕开 IP 桶（等于交出 DoS 面），而把两套 key 塞进一个桶又会让「未认证走 IP、认证走用户」的判定散落在中间件内部。选择保留原 IP 层、认证后新增用户层，每层一个 `tokenBucketLimiter` 实例、一个中间件，顺序即语义。
- **D2 用户桶 key 直接使用 `auth_user_id`，缺失即跳过**：不复用 `requestUserID(c)`（它回落 `demo-user`，会把所有未认证调用方合成一个桶）。用户桶只在 `c.Get(authUserKey)` 命中时计数；认证中间件 + 公开路径白名单已经保证「能走到这里且带身份」的请求才是目标。两个 limiter 实例各自持 map，key 无需再加前缀。
- **D3 新配置两项，0 表示按字段继承**：`user_rps` / `user_burst` 独立继承 `rps` / `burst`，默认值即「每用户与每 IP 同档」，无需额外配置就得到合理语义；只配其中一项时另一项仍继承。负数校验与既有 `rps`/`burst` 挂在同一个开关上：`rate_limit.enabled=true` 时 YAML 与 env 一律启动失败（env 报错带变量名，YAML 报错带字段名），`rate_limit.enabled=false` 时整块惰性、不报错也不生效。是否**生效**仍取决于 `auth.enabled`（关闭时不建用户桶），但**数值校验**不随认证开关变化——负数没有合法含义，开了限流就该在启动时暴露。
- **D4 429 响应与 IP 层逐字一致**：HTTP 200、`code=429`、`message="rate limit exceeded"`、带 `Retry-After`，不新增字段、不在响应体里暴露被哪一层拒绝。客户端退避逻辑只需一套；运维区分靠指标（D5）。配额拒绝仍带 `data.quota` 对象，客户端据 `data` 是否存在区分「预算超限」与「速率超限」。
- **D5 指标 `rate_limit.rejected` + `scope` 标签**：复用 `labelScope`，取值只允许 `ip` / `user`，导出名 `rate_limit_rejected_total`。挂点与 `quota.rejected` 对齐（`Recorder.RecordRateLimited`），`Recorder` 为 nil 时静默跳过。`http_requests_total` 不变（传输码仍是 200），限流可见性只由新计数器承担。
- **D6 验证分层**：单元测试覆盖「继承解析」「桶按 key 隔离」「认证关闭不建用户桶」；集成测试覆盖「A 打满自己的桶返回 429 且 B 仍 200」「公开路由不被用户桶计数」；e2e 用独立实例（`PORT+3`，认证开启、IP 桶放宽、用户桶极小）验证真实链路与指标，不消耗模型配额（用 `GET /api/sessions` 打点）。
- **D7 明确不做**：跨副本共享桶（Redis）、按路由/端点差异化限额、按套餐差异化上限、`X-Forwarded-For` 信任与可信代理配置、配额语义变更。IP key 仍是 TCP 对端，部署在反代后仍需自行评估（沿用 README 已知限制）。

## Acceptance

- [x] `internal/config`：`rate_limit.user_rps` / `user_burst`（默认 0）、`RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST` 覆盖、负值校验、单元测试。
- [x] `internal/httpx`：`RateLimitOptions` 增加用户维度两项与继承解析；`userRateLimitMiddleware` 只对带身份的请求计桶，缺失身份与 `OPTIONS` 直接放行；429 响应与 IP 层共用同一个 helper。
- [x] `router.go`：装配顺序 `CORS → IP 桶 → 认证 → 用户桶`，用户桶仅在 `RateLimit.Enabled && Auth != nil` 时安装。
- [x] `internal/telemetry`：`rate_limit.rejected` 计数器与 `Recorder.RecordRateLimited(scope)`；`scope` 只取 `ip` / `user`。
- [x] 测试：继承与隔离单元测试；集成测试覆盖「用户 A 429 / 用户 B 200」「认证关闭无用户桶」「公开路径不计数」；`go test ./...`、`go vet ./...`、`./scripts/coverage.sh` 通过。
- [x] `./scripts/e2e.sh`：新增场景 K（认证开启的独立实例，用户桶 burst=2），断言用户 A 第三次请求 `code=429` + `Retry-After`、用户 B 仍 200、`rate_limit_rejected_total{scope="user"}` 计数为 1；既有 A–J 场景不回归。
- [x] 文档：README 配置表（:71 一带）、限流段（:244）、鉴权小节（:312-338）、自动化脚本列表（:548-553）、已知限制（:594-596）、P1 收账（:604-606）；`GLOSSARY.md` 新增「限流（Rate Limit）」词条并修正 `用户分域` 与 `Quota` 的交叉引用；`docs/adr/0010-per-user-rate-limit.md`；`config.yaml` 与 `.env.example` 同步。

## Out of Scope

- 跨副本/分布式限流（Redis、一致性哈希），仍为单实例内存态
- 按路由、端点、模型或套餐的差异化限额
- 令牌吊销/黑名单、`iss`/`aud` 校验（P9 的既有边界）
- 可信代理与 `X-Forwarded-For` 解析
- 前端限流提示与重试 UI
