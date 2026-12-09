# P3 配额：预算上限拦截

Status: resolved

## Problem Statement

P2 落了成本账本（`model_calls` 含 `cost_micros`、`started_at`，写入时计价并快照 `price_version`，见 ADR-0002）与聚合查询 API，但成本只能「事后看」，不能「事前拦」。运行一段时间的本地服务，一旦模型失控循环调用、或用户想给实验设预算上限，没有任何机制会在超支时停下来。README 把「配额（预算上限拦截）」列为 P1 不包含，现在补上。

要解决三件具体的事：

1. **预算**：能设置 token 与金额两种预算，支持无期限与每日周期，超限后新回合被明确拒绝。
2. **检查点**：拒绝发生在模型调用之前——回合开始时检查，而不是烧完 token 再报错。
3. **可观测**：超限拒绝是显式信号（响应信封、日志、metrics），而不是静默失败；用量可查。

验收仍然只要求后端：curl、SQLite、`/api/*`，不做前端，不引入外部中间件（沿用 P1 加固决策：配额是进程内状态 + SQLite 查询，单实例足够）。

## Solution

在 `internal/conversation` 的回合启动路径加一个 **quota 检查点**，账本复用 P2 的 `model_calls` 表：

- **记账**：预算按 `model_calls.started_at` 聚合已花的 token 与 `cost_micros`，零新表——`SUM` 查询已经在 store 里，加一个时间窗过滤即可。
- **周期**：`none` / `daily`（本地时区自然日，以回合开始时间为准）。每日预算在每日首次检查时按当天窗口聚合。
- **检查点**：`beginTurn` 拿到会话锁后、调用模型前检查；超限返回 `ErrQuotaExceeded`，HTTP 层映射为信封 `code=429`（语义：预算触顶，非速率限制）——限流也用 429，用 `message` 与可空 `quota` 字段区分。**已经扣过费的回合放行完成**：检查只在回合启动时做，回合中超支不中断（中断进行中的模型调用会让已计费 token 变成沉没成本且无法回滚）。
- **非流式与流式**：`Chat` 与 `Stream` 共用 `beginTurn`，超限响应格式与限流一致（非流式 JSON 信封；流式在建立 SSE 后立即发 `error` 事件再关闭，与现有流式错误路径一致）。
- **观测**：`quota.rejected_total` counter（label: `scope`）；超限拒绝记 Warn 日志（含 scope、limit、observed）。

## User Stories

1. 作为服务使用者，我希望设置每日 token 预算，以便实验失控时当天自动停下。
2. 作为服务使用者，我希望设置总金额预算，以便成本有硬上限。
3. 作为服务使用者，我希望超限原因显式可见（多少/上限多少），以便调整预算或排查异常。
4. 作为服务使用者，我希望查到当前预算、已用量、剩余量，以便主动调整行为。
5. 作为服务使用者，我希望进行中的回合不被预算打断，以便已计费的工作不被浪费。

## Decisions

- **D1 账本复用，不建新表**：预算用量 = `SUM(model_calls)` 按时间窗聚合。价格未知（unpriced）的调用在金额预算下按 0 计入——金额预算只对已计价部分负责；token 预算不受影响。
- **D2 单用户 = 单配额域**：现服务无鉴权，`user_id` 全部为默认值；配额域就是全局。`user_id` 列已存在于 `model_calls`（P2 留了），后续多用户只需把域从「全局」换为「按 user_id」。此为有意简化，非遗漏。
- **D3 `code=429` 但语义区分**：与限流共用 429 信封 code 是项目约定（超限一律 200 + code=429，见 P1 加固 spec），区分靠 `message`（quota vs rate limit）与响应体附带的 `quota` 对象（`limit`/`observed`/`period`/`reset_at`）。
- **D4 周期只做 `none`/`daily`**：`monthly` 等留到有真实需求时。本地时区自然日，重置时刻不配置化——「每日 0 点重置」够用，YAGNI。
- **D5 检查点是准入而非执行中断**：超限拒绝新回合；进行中回合完成。若未来要「回合中超支即停」，是独立决策，不在本期。
- **D6 检查与写入之间的竞态**：检查通过后、本回合成本落库前，并发回合可能同时通过检查导致轻微超支（last-write-wins on race window）。回合级会话锁只串行化同一会话，跨会话并发超支在「单用户本地服务」场景可接受，不引入全局锁。
- **D7 重试回合也记账**：配额检查在 `beginTurn`（幂等重放之前还是之后？——**之后**：幂等重放返回的是已落库结果，不新增成本，放行；新回合才检查）。重试携带相同 idempotency key 且命中记录 → 放行；否则按新回合检查。

## Acceptance

- [x] `quota` 配置段：`enabled`、`token_limit`、`cost_limit_micros`、`period`（none/daily），全部可由 YAML/env 覆盖，非法值（负数、未知 period）启动失败。
- [x] 模型调用前检查：注入「预算已耗尽」状态后，`/api/chat` 与 `/api/chat/stream` 在调用模型前被拒（可通过 mock chatter 断言未被调用）。
- [x] 拒绝时非流式返回 HTTP 200 + `code=429` + quota 对象；流式返回 SSE `error` 事件；两者 message 含上限与已用量。
- [x] `GET /api/quota` 返回当前预算、周期、窗口内已用量（token 与金额）、剩余量、（每日周期时）`reset_at`。
- [x] `quota.rejected_total` 指标可从 `/metrics` 抓到，label `scope=global`。
- [x] 进行中回合不被打断：回合进行中超支，该回合正常完成并落账，下一回合才被拒。
- [x] 幂等重放不消耗预算检查（不拒、不重复计数）。
- [x] `retention` 清理删掉 `model_calls` 旧行后，窗口用量随之下降（配额账本与留存策略天然一致）。
- [x] `go test ./...`、`go vet ./...` 通过；`internal/conversation` 与 `internal/httpx` 覆盖率不低于 80%。
- [x] e2e（真实 Key）：设一个极小每日预算 → 首回合成功，第二回合被拒（`code=429` + quota 字段）→ `/api/quota` 显示已用量与 `reset_at` → 恢复大预算后恢复服务。断言成本数据来自 `model_calls`。（实现偏离说明：配额是进程内 gate，`QUOTA_*` 仅启动时读取，无热更新，「换大预算后恢复」无法在同一实例演示；恢复语义由集成测试 `TestQuotaGateDailyWindowResetsNextDay`（次日窗口外即放行）覆盖，e2e 场景 D 用独立隔离实例验证触顶与拒绝全链路，ticket 05 Answer 有记录。）
- [x] README「P1 不包含」清单更新；GLOSSARY 补 Quota 词条；决策记入 ADR-0003。

## Out of Scope

- 多用户配额域（D2）
- 回合中超支中断（D5）
- monthly/weekly 周期（D4）
- Redis/外部中间件（P1 加固决策沿用）
- 前端预算设置 UI
