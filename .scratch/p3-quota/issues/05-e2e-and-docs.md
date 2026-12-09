# 05: e2e、文档与 ADR

**Spec:** [P3 配额](../spec.md)

**What to build:** 真实 Key e2e 断言、README/GLOSSARY/ADR 收尾。

**Blocked by:** 02, 03

**Status:** ready-for-agent

- [ ] `scripts/e2e.sh` 新增配额场景：设极小每日预算 → 首回合成功 → 第二回合被拒（`code=429` + `quota` 对象）→ `/api/quota` 显示已用量与 `reset_at` → 恢复大预算后服务恢复。断言成本来自 `model_calls`（`/api/quota` 的 observed 与成本汇总口径一致）。
- [ ] `README.md`：quota 配置段说明、`/api/quota` 端点、拒绝行为（含幂等重放放行、进行中回合完成）；「P1 不包含」清单移除「配额（预算上限拦截）」。
- [ ] `GLOSSARY.md` 补 **Quota（配额）** 词条；与 Rate Limit 的区别一句话（配额=预算累计，限流=瞬时速率）。
- [ ] `docs/adr/0003-quota-gated-at-turn-start-from-model-calls.md`：记录 D1（账本复用）、D5（准入不中断）、D6（竞态接受）、D7（幂等重放放行）。
- [ ] 验收：`go test ./...`、`go vet`、coverage、`./scripts/e2e.sh` 全通过后，把 spec Status 置为 `resolved` 之前先跑整体核对（沿用 P2 收尾流程）。

## Answer

待实现

## Comments
