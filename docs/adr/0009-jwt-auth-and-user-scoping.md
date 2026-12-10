# JWT 鉴权与多用户分域以资源服务器方式落地

P9 收掉 P1 清单的最后一项。此前服务是彻底的单用户形态：`conversation.DemoUserID` 写死、`ChatInput.UserID` 从不赋值、配额 `QuotaScope="global"`、`/api/cost/summary` 全局聚合、`/api/traces` 不校验归属。裁决为**只做令牌校验的资源服务器 + 以 `sub` 为边界的用户分域**，不引入账号体系。

## Considered Options

- **只校验令牌（resource server） vs 自带登录/签发/刷新**：不存口令、不发令牌、不做 refresh/revoke，服务只信任共享密钥签出的 HS256 令牌；令牌由外部 IdP 或 `scripts/jwt.sh` 铸造（D1）。账号体系是另一个产品面，YAGNI。
- **`github.com/golang-jwt/jwt/v5` vs 标准库手写 HMAC**：该库已在模块图（MCP SDK 的直接依赖 v5.3.1），无需新增下载；`WithValidMethods(["HS256"])` 与 `WithExpirationRequired()` 直接消灭 `alg=none`、算法混淆与无 `exp` 令牌三类常见错误。密钥短于 32 字节在配置校验与 `NewVerifier` 两处拒绝（D2）。
- **默认关闭 vs 强制开启**：`auth.enabled=false` 时 middleware 不安装，`requestUserID(c)` 回落 `demo-user`，既有测试、脚本与 e2e 零改动；启用后公开路由只留 `/healthz`、`/api/version`、`/metrics` 与 CORS 预检（D3）。
- **401 走项目信封 vs 改用 HTTP 401**：全站约定业务结果看 `code`、HTTP 固定 200；认证失败沿用该惯例（HTTP 200 + `code=401`），四种失败原因折叠为同一句话，只加 `WWW-Authenticate: Bearer`（D4）。
- **`model_calls.user_id` 列 vs 查询时 join `sessions`**：配额在回合启动时按时间窗聚合，join 会让每次检查多一次关联且难以走索引；写入端本来就在 `startTurn` 持有 `session.UserID`，加列 + `(user_id, started_at)` 复合索引最直接。升级前的历史行在 `store.Open` 的 `AutoMigrate` 之后按 `session_id` 从 `sessions` 幂等回填，失败即启动失败（D5）。
- **trace 归属查 `sessions` vs 给 `spans` 也加 `user_id`**：会话是归属的单一事实来源；`spans` 再加一列会制造两处可能漂移的真相。`/api/traces` 先 `GetSession` 校验，`/api/traces/:id` 取到 spans 后用 `spans[0].SessionID` 反查（D6）。
- **认证与授权分离**：middleware 只回答「你是谁」（401）；资源归属由 handler/服务层回答「你能不能看」（403 或 not found）。不把资源 ID 解析塞进认证层（D7）。

## Consequences

- **令牌生命周期不在本服务**：签发、轮换、吊销都由外部负责；换密钥需要重启服务（配置只在启动时读取）。
- **不校验 `iss`/`aud`**：当前只信任共享密钥；接入多 issuer 的 IdP 时再加，属后续工作。
- **配额语义变化**：同一套 limit 按用户独立生效，`QuotaScope` 与指标标签从 `global` 改为 `user`；auth 关闭时只有 `demo-user`，效果与全局配额一致。
- **遥测隔离**：`/api/cost/summary` 只聚合当前用户；他人的 trace 详情返回与不存在相同的 `trace not found`，避免用 trace ID 探测存在性；内部错误仍如实走 500。
- **历史数据**：`user_id` 为空的历史 `model_calls` 在启动时回填；回填只触碰空值，幂等。
- **`/metrics` 保持公开**：探针与 Prometheus 抓取不携带令牌；对外暴露前仍需自行加访问控制。
