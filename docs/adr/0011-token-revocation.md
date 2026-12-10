# 令牌吊销以「同库两张表 + 本地 CLI」落地

P9 把服务做成只校验令牌的资源服务器，并明确「签发、轮换、吊销都由外部负责」。P11 只收回其中一条：**吊销**。HMAC 共享密钥签出的令牌一旦泄漏，过去只能等 `exp` 或换密钥（换密钥要重启并让所有客户端换令牌）；现在服务在验签之后查一次同库里的吊销表，写入由本地命令 `cmd/tokenctl` 完成（D1）。

## Considered Options

- **本地 CLI vs HTTP 管理端点**：服务没有角色体系，新增管理端点要再造一套凭据与授权语义，还会成为新的提权面；`tokenctl` 直接读写服务用的同一个 SQLite，代价是必须能在主机上执行（D1）。
- **令牌哈希黑名单 vs 按 `jti` 吊销**：现有令牌与 `scripts/jwt.sh` 都没有 `jti`，按哈希建黑名单不需要改签发端，也不存令牌原文；用户级用 `iat` cutoff 一次作废一批，不必逐条枚举（D2）。
- **同库 vs 独立吊销存储**：吊销表与业务数据同库，备份/迁移/事务边界都只有一套；代价是多副本部署时必须共享同一个 SQLite 才生效，这在当前单实例形态下不是新增限制（D3）。
- **检查点放在验签后、写身份前 vs 放在 handler**：放在中间件里让「验签 → 查吊销 → 写身份」三步只在一处，handler 拿到的身份一定已通过吊销检查（D4）。
- **查询失败拒绝（500） vs 放行（fail open）**：配额查询失败选择放行，因为它只是预算保护；吊销失败放行等于吊销失效，因此返回 `code=500`，且不写身份——同时也不用 401，避免把「库坏了」伪装成「令牌无效」（D4）。
- **秒级 cutoff vs 纳秒**：`revoked_before` 截断到秒、判定用严格小于，使 `tokenctl` 与 e2e 可确定复现；代价是同一秒内签发的令牌不受这次 cutoff 影响（D5）。
- **`auth.rejected{reason}` vs 复用 `http.requests`**：401 在传输层仍是 200，既有序列里看不出原因；独立计数器与 `rate_limit.rejected` 同构，`reason` 是新增的低基数闭集（D6）。
- **CLI 的 `exp` 只用于清理，不参与判定 vs 要求令牌未过期**：吊销只看哈希与 cutoff，`exp` 仅决定这行何时可被 prune，因此允许读未验签的载荷（D7）；它与「启动时与每次写入后 prune vs 常驻 goroutine」（D8）一起构成「吊销记录自己会过期」的闭环：吊销表只由 CLI 写，两处各调一次 `PruneRevocations` 就够，不为此新增后台任务。

## Consequences

- **服务仍是纯 reader**：`cmd/server` 只读吊销表，唯一写入者是 `tokenctl`；漏装配 `Deps.Revocations` 等于吊销失效，因此 `cmd/server` 无条件装配，nil 只留给测试与降级。
- **401 不区分原因**：被吊销与签名错误、过期完全同形（HTTP 200 + `code=401` + `WWW-Authenticate: Bearer`）；区分靠 `auth_rejected_total{reason="missing"|"invalid"|"revoked"}`。
- **无 `iat` 的令牌在有 cutoff 时一律拒绝**：无法证明它是吊销之后签发的；`scripts/jwt.sh` 一直写 `iat`，这类令牌只来自手工构造。
- **黑名单行带 `expires_at`**：到期即被 prune 删除，记录不会无限增长；用户 cutoff 一行一用户、永久保留。
- **单实例语义**：吊销只在共享同一个 SQLite 的进程里生效；跨副本共享吊销、按 `jti` 精确吊销、`iss`/`aud`、密钥轮换与 JWKS 都不在本阶段。CLI 用 `config.LoadStorage()` 只解析存储侧配置（`SQLITE_PATH` / `SQLITE_*`），不需要模型 Key。
