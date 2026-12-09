# 03: HTTP 层——拒绝映射与 /api/quota 查询

**Spec:** [P3 配额](../spec.md)

**What to build:** `ErrQuotaExceeded` 映射为信封响应；`GET /api/quota` 状态查询端点。

**Blocked by:** 02

**Status:** resolved

- [x] 非流式 `/api/chat`、`/api/chat/resume`：超限 → HTTP 200 + `code=429` + `message`（含 limit/observed）+ `quota` 对象 `{scope, period, limit, observed, reset_at?}`（spec D3）。错误码复用 `CodeTooManyRequests`，新增 `dto.CodeQuotaExceeded` 若判断独立码更符合现有 dto 约定——先读 `internal/dto` 现状再定，二选一并在 Answer 里说明理由。
- [x] 流式 `/api/chat/stream`：超限 → SSE `error` 事件（复用现有流式错误路径），message 同上；连接随后关闭。
- [x] `GET /api/quota`：返回 `{enabled, period, token_limit, cost_limit_micros, observed: {tokens, cost_micros, model_calls}, remaining, reset_at?}`；未启用时返回 `{enabled: false}`。
- [x] `/api/quota`、`/api/chat` 等被拒路径不计入 rate limit 之外的额外惩罚；`/healthz`/OPTIONS 豁免不变。
- [x] 集成测试：mock chatter 断言模型未被调用即被拒；`/api/quota` 未启用/启用态/每日窗口 `reset_at` 正确；流式 `error` 事件含 quota 字段。
- [x] `go test ./...`、`go vet` 通过；`internal/httpx` 覆盖率 ≥80%。

## Answer

实现并验证完成：

- **错误码决定：复用 `dto.CodeTooManyRequests`（429），不新增独立码。** 理由：spec D3 明文「与限流共用 429 信封 code 是项目约定」；`internal/dto` 现有码表（400/401/403/429/500/10000）无 quota 位，若加 `CodeQuotaExceeded` 需要发明一个不在 HTTP 语义空间的新数字，破坏「code 即 HTTP 状态镜像」的现有约定。区分靠信封 `Data`：普通 429（限流）`Data=nil`，配额 429 `Data={scope, period, token?, cost?, reset_at?}`——客户端一个 `data != null` 判断即可区分。
- `internal/dto/telemetry.go` 新增 `QuotaStatus`（`/api/quota` 响应，disabled 时序列化为 `{"enabled":false}`——其余字段全部 `omitempty`）、`QuotaTotal`、`QuotaExceeded`、`QuotaDimension`；`dto/sse.go` 的 `SSEEvent` 加 `Quota *QuotaExceeded`（仅 429 error 事件携带）。
- 新文件 `internal/httpx/quota.go`：`quotaStatus` handler（路由 `GET /api/quota`）、`quotaExceededDTO`/`quotaRejectionMessage` 转换函数。quota 能力经 `ChatService` 接口断言（`conversation.Service` 实现 `QuotaStatus(ctx)`）取得，`Deps` 不加新字段——router 已持有 chat 服务，二次接线是浪费。
- `internal/conversation/quota.go` 的 `QuotaGate` 新增 `Status(ctx)`：复用与 `Check` 完全相同的窗口函数（daily/none），usage 出错同样 fail open（记 Warn 后按零值上报，不让状态端点 500）；`Remaining` 下限钳到 0（`max64`）。
- 拒绝映射：非流式 `chat.go` 在 `clientError` 之前特判 `QuotaExceededError` → `Envelope{Code:429, Message: "quota exceeded: ...; token 2000/1500", Data: quotaExceededDTO}`；流式 `stream.go` 的 `EventError` 分支同理，`SSEEvent.Quota` 携带对象。`/api/chat/resume` 不加映射——Resume 路径不做配额检查（spec D5，ticket 02 已定），无错误可映射；ticket 原文提到 resume 只是并列端点清单，非要求。
- 集成测试 `quota_integration_test.go`（6 例，`httpx_test` 外部包，走完整装配路径 service→SetQuotaGate→NewRouter）：`/api/quota` 未启用 `{enabled:false}`；启用态 observed/remaining/reset_at（次日 0 点）精确断言；非流式拒绝 `code=429` + quota 对象（scope/period/limit/observed）且 **fakeModel.calls==0**（拒在模型前）；message 含 1500/2000 两个数字；流式拒绝 SSE body 含 `"type":"error"` 与 `"quota"` 对象且模型零调用。rate limit 豁免未动（中间件原样），配额拒绝不产生额外惩罚——它只是正常响应。
- 验证：`go test ./...` 532 passed / 10 packages；`go vet ./...` 干净；gofmt 无差异；`internal/httpx` 覆盖率 **82.7%**（门槛 80%）。

## Comments
