# P9 JWT 鉴权与多用户分域

Status: resolved

## Problem Statement

README 的「P1 不包含」里最后一项是「JWT 与多用户鉴权」，并注明「配额已按全局单用户落地，多用户分域随 JWT 一起做」。当前服务是彻底的**单用户**形态：

1. **身份是写死的**：`conversation.DemoUserID = "demo-user"`，HTTP 层四处直接引用（`sessions.go:31,52,69,109`），`ChatInput.UserID` / `ResumeInput.UserID` 字段存在但 HTTP 层从不赋值。任何人都能读写「demo-user」的全部会话。
2. **API 无认证**：所有 `/api/*` 端点对任何能连上端口的人开放。服务一旦不只听 `127.0.0.1`，就是完全裸奔。
3. **配额是全局的**：`QuotaScope = "global"`，用量从整张 `model_calls` 表累计——一个用户耗尽预算，所有人一起被拒。
4. **遥测不隔离**：`/api/cost/summary` 全局聚合；`/api/traces?session_id=` 与 `/api/traces/:id` 都不校验归属，拿到会话 ID 或 trace ID 就能看别人的调用链与成本。

## Solution

把服务变成一个**只校验令牌的资源服务器**（resource server），身份即 JWT 的 `sub`，并把身份贯穿到会话、配额与遥测：

- **令牌校验**（`internal/auth`）：HS256 共享密钥，拒绝其它算法（含 `none`），要求 `exp` 且 `sub` 非空。不提供登录、签发、刷新、吊销——令牌由外部 IdP 或运维脚本用同一密钥签发（`scripts/jwt.sh` 供本地与 e2e 使用）。
- **认证中间件**（`internal/httpx`）：`auth.enabled=true` 时 `/api/*` 全部要求 `Authorization: Bearer`，`/healthz`、`/api/version`、`/metrics` 与 CORS 预检保持公开；失败返回项目惯例 HTTP 200 + `code=401`，并带 `WWW-Authenticate: Bearer`。默认 `auth.enabled=false` 回落到 `demo-user`，现有测试与 e2e 零改动。
- **身份贯穿**：middleware 把用户放进 gin context；所有 handler 用 `requestUserID(c)`（未认证时回落 `DemoUserID`）构造 `ChatInput`/`ResumeInput` 与查询，不再硬编码。
- **配额按用户分域**：`model_calls` 增 `user_id` 列（写入端从会话带入），`SumQuery` / `AggregateQuery` 支持用户过滤；配额检查与 `GET /api/quota` 都只看当前用户；`QuotaScope` 由 `"global"` 改为 `"user"`。历史行启动时从 `sessions` 一次性回填。
- **遥测隔离**：`/api/cost/summary` 只聚合当前用户；`/api/traces?session_id=` 校验会话归属（他人的会话按现有会话端点惯例返回 403），`/api/traces/:id` 的他人 trace 返回「trace not found」。

## User Stories

1. 作为部署者，我希望开启 `auth.enabled` 后，没有合法 Bearer 令牌的请求无法调用任何 `/api/*` 端点，健康检查与指标仍可被探针抓取。
2. 作为用户 A，我希望我的会话、消息、追踪与成本报表只有我自己能看到；用户 B 即使猜到会话 ID 也读不到。
3. 作为用户 A，我希望配额只统计我自己的用量：B 用超预算不会让我被拒绝，反之亦然。
4. 作为代码学习者，我希望「认证失败」「归属不符」「配额超限」三件事在代码里各自只有一处判定，能顺着一个函数读懂。
5. 作为运维者，我希望令牌密钥只经环境变量注入，未配置时启动即失败，而不是带着空密钥裸奔。

## Decisions

- **D1 只做令牌校验，不提供登录/签发**：不存口令、不发令牌、不做 refresh/revoke，服务是纯 resource server。理由：YAGNI + 不自己实现账号体系；令牌由外部 IdP 或 `scripts/jwt.sh` 用共享密钥签发。登录页、注册、用户表都不在本阶段。
- **D2 用 `github.com/golang-jwt/jwt/v5`，只接受 HS256**：该库已在模块图（MCP SDK 的直接依赖 v5.3.1，无需新增下载）。校验时固定 `WithValidMethods(["HS256"])`、`WithExpirationRequired()`，`sub` 去空格后非空且长度 ≤256；`alg=none`、无 `exp`、签名不符、过期全部拒绝。密钥短于 32 字节在配置校验与 `NewVerifier` 两处都拒绝。
- **D3 默认关闭，行为向后兼容**：`auth.enabled=false` 时 middleware 不安装，handler 的 `requestUserID(c)` 回落 `conversation.DemoUserID`，现有单用户测试与 e2e 不变。启用后公开路由仅 `/healthz`、`/api/version`、`/metrics`（探针与抓取器不携带令牌）与 `OPTIONS` 预检；其余 `/api/*` 一律 401。
- **D4 401 走项目信封惯例**：HTTP 状态保持 200，`code=401`，`message` 统一为 `authentication required`（不区分「缺令牌」与「令牌不合法」，避免给探测者信息），并设 `WWW-Authenticate: Bearer`。认证失败在 rate limit 之后判定，未认证流量照常受 IP 限流。
- **D5 配额按用户，历史数据回填**：`model_calls.user_id` 在写入时从 `TurnAttrs.UserID` 带入（`startTurn` 取 `session.UserID`）；`SumQuery`/`AggregateQuery` 的 `UserID` 为空表示不过滤（报告接口仍需全量能力），配额与 `/api/quota` 永远带当前用户。`QuotaScope = "user"`；同一套限额按用户独立计算。启动时执行一次幂等 SQL，把 `user_id=''` 的历史行按 `session_id` 从 `sessions` 回填。
- **D6 遥测归属以会话为准**：`spans` 不新增 `user_id`，trace 的归属通过其 `session_id` 查 `sessions.user_id` 判定（单一事实来源）。`/api/traces` 用 `GetSession` 校验，他人的会话按现有会话端点惯例返回 403；`/api/traces/:id` 取到 spans 后校验 `spans[0].SessionID` 的归属，失败返回 `CodeBadRequest + "trace not found"`，不泄露 trace 是否存在；会话服务未装配时直接按内部错误拒绝，不跳过校验。会话/消息/会话用量端点已通过 `GetSession(userID, id)` 隔离，无需改动语义。
- **D7 认证与授权分离**：middleware 只回答「你是谁」（401）；资源归属由各 handler/服务层回答「你能不能看」（403 或 not found）。两者不混在一个中间件里，避免把资源 ID 解析逻辑塞进认证层。

## Acceptance

- [x] `internal/config`：`auth.enabled`（默认 false）与 `auth.jwt_secret`；`AUTH_ENABLED` / `AUTH_JWT_SECRET` env 覆盖；启用时密钥必填且 ≥32 字节；单元测试。
- [x] `internal/auth`：`NewVerifier` + `UserID(token)`；覆盖有效令牌、签名不符、过期、`alg=none`、缺 `exp`、缺 `sub`、超长 `sub`；单元测试。
- [x] `internal/httpx`：认证 middleware（公开路由、`OPTIONS`、Bearer 解析、401 信封、`WWW-Authenticate`）；`requestUserID(c)` 回落 `DemoUserID`；sessions/chat/stream/quota/telemetry handlers 全部改用请求用户；集成测试覆盖「无令牌 401 / 有效令牌 200 / 关闭时 demo-user 不变」。
- [x] 每用户配额：`ModelCall.UserID` + 索引；`TurnAttrs.UserID` 贯通写入；`SumQuery.UserID` / `AggregateQuery.UserID`；`QuotaGate.Check/Status(ctx, userID)`；`QuotaScope="user"`；历史行回填；测试覆盖「A 超限不影响 B」。
- [x] 遥测隔离：`costSummary` 按当前用户过滤；`listTraces`/`traceDetail` 校验归属；测试覆盖跨用户读取被拒或 not found。
- [x] `go test ./...`、`go vet`、`./scripts/coverage.sh` 通过；`./scripts/e2e.sh` 原八场景不回归，并新增认证场景（无令牌 401、用户 B 看不到用户 A 的会话与成本）。
- [x] README 移除「JWT 与多用户鉴权」未完成项并新增「鉴权与多用户」小节（配置、令牌形态、公开路由、401 语义、配额分域）；`scripts/jwt.sh`；GLOSSARY 补词条；ADR-0009 记录 D1–D7。

## Out of Scope

- 登录/注册/用户表、口令存储、refresh token、令牌吊销/黑名单
- RS256/JWKS、`iss`/`aud` 校验（当前只信任共享密钥；接外部 IdP 时再加）
- RBAC/角色、按端点授权、按用户的差异化配额上限
- 按用户限流（限流仍按客户端 IP）
- 前端登录态与令牌管理
- 多租户数据分库/分表
