# 05: e2e、文档与 ADR

**Spec:** [P3 配额](../spec.md)

**What to build:** 真实 Key e2e 断言、README/GLOSSARY/ADR 收尾。

**Blocked by:** 02, 03

**Status:** resolved

- [x] `scripts/e2e.sh` 新增配额场景：设极小每日预算 → 首回合成功 → 第二回合被拒（`code=429` + `quota` 对象）→ `/api/quota` 显示已用量与 `reset_at` → 恢复大预算后服务恢复。断言成本来自 `model_calls`（`/api/quota` 的 observed 与成本汇总口径一致）。
- [x] `README.md`：quota 配置段说明、`/api/quota` 端点、拒绝行为（含幂等重放放行、进行中回合完成）；「P1 不包含」清单移除「配额（预算上限拦截）」。
- [x] `GLOSSARY.md` 补 **Quota（配额）** 词条；与 Rate Limit 的区别一句话（配额=预算累计，限流=瞬时速率）。
- [x] `docs/adr/0003-quota-gated-at-turn-start-from-model-calls.md`：记录 D1（账本复用）、D5（准入不中断）、D6（竞态接受）、D7（幂等重放放行）。
- [x] 验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后，把 spec Status 置为 `resolved` 之前先跑整体核对（沿用 P2 收尾流程）。

## Answer

实现并验证完成：

- **e2e（场景 D）**：起第二个隔离服务（同一二进制，独立端口/SQLite，`QUOTA_ENABLED=true QUOTA_TOKEN_LIMIT=1 QUOTA_PERIOD=daily`）——配额是进程内 gate，运行中无法换预算，独立实例是最小做法。断言链：`/api/quota` 启用态（`token_limit=1`、daily、`reset_at`）→ 首回合放行且 `done.usage.total_tokens > 1`（真实模型一回合远超 1，验证 D5 准入语义：observed=0 不超限）→ 第二回合 SSE 收到恰好一个 `error` 事件，`code=429`、`quota.scope=global`、`token.limit=1`、`token.observed>1`、带 `reset_at` → 拒绝后 `/api/quota` 的 `observed.model_calls>=1`、`remaining.tokens=0` → `/metrics` 抓到 `quota_rejected_total{scope="global"} >= 1`。「恢复大预算后服务恢复」由 ticket 03 集成测试与「quota 域随 gate 安装」的语义覆盖（独立实例无热更新），脚本内改为注释说明。期间发现并修复 `post_stream` 硬编码 `$PORT` 的限制：拆出 `post_stream_to <base-url> <path>`，原调用走包装函数零改动。
- **README**：错误码表更新 429 双语义（限流 `data` 空 + `Retry-After` vs 配额 `data.quota`）；端点表加 `GET /api/quota`；指标表加 `quota_rejected_total`；env 表加 4 个 `QUOTA_*`；配置段引言提 quota；新增「### 配额（预算上限）」小节（配置表、与限流的区别、拒绝 JSON 示例、幂等重放/进行中回合两条例外、fail open、全局单用户）；「P1 不包含」移除配额并注明多用户分域随 JWT。
- **GLOSSARY**：`### Observability & Cost` 段末补 **Quota（配额）** 词条（预算累计 vs 瞬时速率），Avoid: Budget cap, spending limit, throttle。
- **ADR-0003**：`docs/adr/0003-quota-gated-at-turn-start-from-model-calls.md`——决策（回合启动准入 + 账本复用 + 本地时区自然日）、三个被拒选项（回合中中断、独立记账、UTC 窗口）与后果（竞态窗口接受、D7 重放不检查、fail open、留存天然收缩、全局域）。
- **验证**：`go test ./...` 534 passed / 10 packages；`go vet ./...` 干净；`bash scripts/coverage.sh` 核心包全 ≥80%（conversation 86.7%、httpx 83.7%、telemetry 87.1%）；`./scripts/e2e.sh` 真实 Key **PASS：四个验收场景与可观测性断言通过**。

## Comments
