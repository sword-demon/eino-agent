# 03: HTTP 层——拒绝映射与 /api/quota 查询

**Spec:** [P3 配额](../spec.md)

**What to build:** `ErrQuotaExceeded` 映射为信封响应；`GET /api/quota` 状态查询端点。

**Blocked by:** 02

**Status:** ready-for-agent

- [ ] 非流式 `/api/chat`、`/api/chat/resume`：超限 → HTTP 200 + `code=429` + `message`（含 limit/observed）+ `quota` 对象 `{scope, period, limit, observed, reset_at?}`（spec D3）。错误码复用 `CodeTooManyRequests`，新增 `dto.CodeQuotaExceeded` 若判断独立码更符合现有 dto 约定——先读 `internal/dto` 现状再定，二选一并在 Answer 里说明理由。
- [ ] 流式 `/api/chat/stream`：超限 → SSE `error` 事件（复用现有流式错误路径），message 同上；连接随后关闭。
- [ ] `GET /api/quota`：返回 `{enabled, period, token_limit, cost_limit_micros, observed: {tokens, cost_micros, model_calls}, remaining, reset_at?}`；未启用时返回 `{enabled: false}`。
- [ ] `/api/quota`、`/api/chat` 等被拒路径不计入 rate limit 之外的额外惩罚；`/healthz`/OPTIONS 豁免不变。
- [ ] 集成测试：mock chatter 断言模型未被调用即被拒；`/api/quota` 未启用/启用态/每日窗口 `reset_at` 正确；流式 `error` 事件含 quota 字段。
- [ ] `go test ./...`、`go vet` 通过；`internal/httpx` 覆盖率 ≥80%。

## Answer

待实现

## Comments
