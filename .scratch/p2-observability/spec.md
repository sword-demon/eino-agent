# P2 可观测性与成本：metrics / trace / 成本

Status: ready-for-agent

## Problem Statement

P1 交付了可用的对话闭环，但运行时是个黑盒：一次回答花了多少 token、多少钱，哪一步慢、慢在模型还是工具，子 Agent 的调用链长什么样，全部只能靠读日志和猜。README 已经把「配额与成本记录」「OTel/Trace」列为 P1 不包含，现在补上这三块。

要解决三件具体的事：

1. **成本**：每个回合、每次模型调用（含子 Agent）用了多少 token、按当时价格折合多少钱，可按会话、模型、Agent 聚合查询。
2. **追踪**：一次请求里 HTTP、回合、Agent、模型调用、工具调用各自的耗时与父子关系可回看，不依赖外部服务。
3. **指标**：HTTP 与 Agent 运行的关键计数/耗时能用标准 `/metrics` 抓到，可接 Prometheus/Grafana。

验收仍然只要求后端：curl、SQLite、`/metrics` 和 `/api/*`，不做前端。

## Solution

引入一个 `internal/telemetry` 深模块，以 **Eino callback 作为唯一采集接缝**，同一次事件流投影出三样东西：

- **Trace**：OTel SDK 产生 span（HTTP 请求 → 回合 → Agent → 模型调用 / 工具调用），默认经自定义 SpanProcessor 落 SQLite；OTLP 导出到 Jaeger 是可选配置。
- **Cost**：每次模型调用一行 `model_calls`，写入时按价格表算出整数微元成本并快照 `price_version`。
- **Metrics**：OTel Meter + Prometheus exporter，暴露 `/metrics`；HTTP 指标由 Gin 中间件产生，模型/工具/回合指标由回调产生。

身份约定（见 `docs/adr/0001`、`docs/adr/0002`）：请求 ID 即 Trace ID；回合 ID（`turn_id`）沿用检查点 ID，中断与恢复共享同一个 `turn_id`，因此一次回合可以对应两条 trace。

## User Stories

### 成本

1. 作为代码学习者，我希望每个回合结束后能看到本次的 token 用量和花费，以便知道一次问答大概多少钱。
2. 作为代码学习者，我希望看到每条 assistant 回答对应的用量和成本，以便回看时判断哪次提问最贵。
3. 作为代码学习者，我希望按会话、模型、Agent 聚合成本，以便知道钱花在主 Agent 还是子 Agent、哪个模型上。
4. 作为运维者，我希望成本按写入时的价格快照计算，以便改价后历史账单不会变。
5. 作为运维者，我希望价格表里没有的模型被标记为未定价而不是报错或算成 0 元，以便不会静默错账。
6. 作为代码学习者，我希望中断时也能看到已发生调用的部分成本，以便知道一个被卡住的回合已经花了多少。

### 追踪

7. 作为运维者，我希望按 trace ID 看到 span 树和每段耗时，以便定位慢在模型、工具还是持久化。
8. 作为运维者，我希望恢复前后属于同一个回合的调用能被归到一起，以便看到完整回合的成本，而不是两段。
9. 作为代码学习者，我希望看到子 Agent（repo_analyzer、project_qa）内部的模型与工具调用，以便理解 AgentTool 嵌套执行链。
10. 作为隐私敏感的用户，我希望 trace 里不存 prompt 和回复正文，以便观测数据不会成为第二份聊天记录。

### 指标

11. 作为运维者，我希望 `/metrics` 暴露 HTTP 请求数/耗时、回合数/耗时、模型调用数/耗时/token、工具调用数/耗时、成本累计，以便接 Prometheus。
12. 作为运维者，我希望指标标签里没有会话 ID、请求 ID 这类高基数维度，以便 Prometheus 不被撑爆。
13. 作为运维者，我希望有 Go runtime 与进程指标，以便看内存和 goroutine。

### 数据生命周期与稳定性

14. 作为运维者，我希望遥测数据默认保留 30 天并自动清理，以便 SQLite 不会无限增长。
15. 作为运维者，我希望遥测写入失败只记日志、绝不影响对话结果，以便观测故障不会变成业务故障。
16. 作为运维者，我希望关闭 OTLP 时不需要任何外部服务，以便保持「clone 下来就能跑」。

## Implementation Decisions

### 1. 范围与分期

本期包含：成本记录与查询、trace 采集与查询、Prometheus 指标、留存清理、相关配置与测试。

本期不包含：前端界面（后续单独做）、配额/预算上限与拦截、告警、Grafana 看板、模型自动重试、多用户归因（仍是 `demo-user`）、prompt 内容级追踪。

验收方式不变：`go test ./...`、`go test -race ./...`、`go vet ./...`、`scripts/coverage.sh`，以及扩展后的 `scripts/e2e.sh`。

### 2. 模块边界

新增 `internal/telemetry`，对外只暴露很小的面：

- `New(cfg, store, logger)`：构造 Recorder（TracerProvider、MeterProvider、价格表、span 缓冲）。
- `Middleware()`：Gin 中间件，产生 HTTP span 与 HTTP 指标。
- `StartTurn(ctx, attrs)` / `FlushTurn(ctx) (Summary, error)`：回合边界。
- `CallbacksFrom(ctx) []callbacks.Handler`：供 Agent 的 `adk.WithCallbacks` 取用。

内部按职责拆文件：`collector.go`（回合累积与 flush）、`cost.go`（价格表与计价）、`trace.go`（span 构建与 SQLite SpanProcessor）、`metrics.go`（instrument 与 `/metrics`）、`http.go`（Gin 中间件）。

持久化放 `internal/store/telemetry.go`：`ModelCall`、`Span` 两个模型，批量写入、查询、聚合、按时间清理方法。

HTTP 端点在 `internal/httpx/telemetry.go`。`conversation` 只负责开始/结束回合、把 usage/cost 放进事件与响应；`agent` 只负责把 ctx 里的回调塞进 `runOptions`。业务代码不感知价格与数据库。

依赖方向：`httpx → telemetry → store`；`conversation → telemetry`；`agent → telemetry`（仅回调提取）。`store` 不依赖 `telemetry`。

### 3. 采集接缝

用 `adk.WithCallbacks` 按 run 注入一个 handler，覆盖 agent / model / tool 三层：

- **agent 回调**：OnStart 开 agent span，OnEnd/OnError 关闭；`RunInfo.Name` 给出 `compose`、`repo_analyzer`、`project_qa`。
- **model 回调**：OnStart 开 model span；`OnEndWithStreamOutput` 读取流末尾带用量的空消息，取 `ResponseMeta.Usage`（prompt / completion / cached / total）；`OnEnd` 走非流式分支；OnError 记失败。
- **tool 回调**：OnStart/OnEnd/OnError 记录工具名、耗时、状态。

回合内的用量与 span 先累积在内存，回合结束时一次 flush。**不使用**全局 `AppendGlobalHandlers`（避免测试间互相污染），只按 run 注入。

### 4. 身份与 span 树

- **Trace ID** = 请求 ID（`X-Request-ID` 或自动生成的 UUID），去掉横线后 32 个 hex 字符，直接作为 OTel TraceID。信封里的 `trace_id` 字段语义不变。非 UUID 的客户端请求 ID 用 SHA-256 派生 32 位 trace ID，后续的查询接口（ticket 04）用同样派生，保证可查。
- **Turn ID** = 本次运行的检查点 ID；恢复时复用审批记录里的检查点 ID，因此中断+恢复共享 `turn_id`。
- **span 树**：

```
HTTP 请求 (POST /api/chat/stream)
└── turn (turn_id, session_id, project_path)
    ├── agent: compose
    │   ├── model call (agent=compose, model, tokens, cost)
    │   ├── tool call (project_scan / terminal_exec / ...)
    │   └── tool call repo_analyzer
    │       └── agent: repo_analyzer
    │           ├── model call
    │           └── tool call
    └── ...
```

- 只有 `/api/chat`、`/api/chat/stream`、`/api/chat/resume` 建 span；其他接口只计入 HTTP 指标。
- 采样固定 100%，不引入采样配置。
- span 只存元数据：名称、kind、起止时间、状态、模型名、Agent 名、工具名、token 用量、成本、错误信息；**不存 prompt、回复正文、工具参数或结果**。

### 5. 成本模型

- 计价对象：一次实际模型调用（含子 Agent 的调用）。
- token 来源：`ResponseMeta.Usage`；`cached` 取 `PromptTokenDetails.CachedTokens`；`prompt_miss = prompt - cached`（负数夹到 0）。`cached` 上限夹到 `prompt`：异常 provider 数据不能按超过实际输入的 token 计费。
- 价格表按模型名配置，单位「元/百万 token」：`input_cache_hit`、`input_cache_miss`、`output`。
- 写入时计价：`cost_micros = round(cached×input_cache_hit + miss×input_cache_miss + completion×output)`，其中价格是「元/百万 token」，数值上等于「微元/token」，所以公式无需再除 1e6。结果存 `int64` 微元。
- 价格表里没有该模型：`cost_micros` 为 NULL、`price_version` 为空、响应里 `unpriced=true`，不阻断请求。
- 改价必须同时改 `pricing.version`；历史行保留旧版本号，不提供重新计价。
- 货币来自 `pricing.currency`（默认 `CNY`），随每条记录存储。

### 6. 数据模型

`model_calls`（一行 = 一次模型调用）：

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | TEXT PK | UUID |
| `trace_id` | TEXT | 请求 ID |
| `turn_id` | TEXT | 检查点 ID，跨恢复稳定 |
| `session_id` | TEXT | 会话 |
| `message_id` | TEXT NULL | flush 时回填 |
| `agent` | TEXT | compose / repo_analyzer / project_qa |
| `model` | TEXT | 模型名 |
| `prompt_tokens` | INT | |
| `cached_tokens` | INT | |
| `completion_tokens` | INT | |
| `total_tokens` | INT | |
| `cost_micros` | BIGINT NULL | NULL = 未定价 |
| `currency` | TEXT | 未定价时为空 |
| `price_version` | TEXT | 未定价时为空 |
| `status` | TEXT | ok / error |
| `error_message` | TEXT | 失败时截断后的错误 |
| `started_at` | DATETIME | |
| `duration_ms` | BIGINT | |

`spans`（一行 = 一个 span）：

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | TEXT PK | span ID（16 hex） |
| `trace_id` | TEXT | |
| `parent_span_id` | TEXT NULL | 根 span 为空 |
| `turn_id` | TEXT | |
| `session_id` | TEXT | |
| `name` | TEXT | e.g. `model.call`、`tool.repo_analyzer` |
| `kind` | TEXT | server / internal |
| `agent` | TEXT | 空串 = 该 span 不适用 |
| `model` | TEXT | 空串 = 该 span 不适用 |
| `tool` | TEXT | 空串 = 该 span 不适用 |
| `status` | TEXT | ok / error / cancelled |
| `error_message` | TEXT | |
| `started_at` | DATETIME | |
| `duration_ms` | BIGINT | |
| `attributes` | TEXT | JSON 对象，默认 `{}`，仅元数据 |

索引：`model_calls(turn_id)`、`model_calls(session_id, started_at)`、`model_calls(started_at)`、`spans(trace_id)`、`spans(turn_id)`、`spans(started_at)`。两张表走现有 `AutoMigrate`。

聚合一律读时 `SUM/GROUP BY`，不建聚合表。

### 7. 写入与失败语义

- 回合内累积在内存；回合结束用一个 SQLite 事务批量写 `model_calls` 与 `spans`。
- 例外：HTTP 根 span 单独写一次。handler 在写响应之前就 flush 回合，根 span 要带上最终状态码（`http.response.status_code`、5xx 时 `eino.status=error`）就必须等响应写完，因此中间件在 `c.Next()` 之后 `End()` 根 span 并按同一 trace ID 补写一次 `spans`（仅一行）。回合批次已落库才补写；补写失败只记日志。代价：两次写之间进程崩溃时该 trace 缺根 span，接受。
- 被中断的回合：先 flush 已发生的调用，恢复后继续追加同一个 `turn_id`。
- 客户端断开：已发生的调用照常落库，turn/agent span 标记 `cancelled`。
- 幂等重放：不调用模型，不新增记录。
- 模型调用失败：记一行 `status=error`、token 为 0、成本 NULL，供错误率指标使用。
- flush 失败：只记日志，不改 HTTP/SSE 结果。
- 进程崩溃：丢失尚未 flush 的当前回合记录，接受，不做补偿。
- 指标在事件发生时即时更新，进程内状态，不落库、不随重启保留。

### 8. HTTP / SSE 契约

**SSE `done` 与 `interrupt` 事件**、**非流式响应**新增：

```json
{
  "usage": {"prompt_tokens": 0, "cached_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
  "cost": {"amount_micros": 0, "currency": "CNY", "unpriced": false}
}
```

`interrupt` 里是「到目前为止」的部分用量；`unpriced=true` 时 `amount_micros=0`。

**新增接口**（均走统一信封，除 `/metrics`）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/metrics` | Prometheus 文本，`Content-Type: text/plain; version=0.0.4`，不走信封 |
| GET | `/api/sessions/:id/usage` | 会话用量：totals、按回合、按 Agent 聚合 |
| GET | `/api/cost/summary` | `from`、`to`（RFC3339）、`group_by=model\|agent\|session`，返回分组聚合与 totals；每行含 `unpriced_calls`，用于说明有多少调用未计价 |
| GET | `/api/traces` | `session_id`、`limit`，按时间倒序的 trace 列表 |
| GET | `/api/traces/:trace_id` | span 树 JSON |

- 消息列表 `GET /api/sessions/:id/messages` 的 assistant 消息增加 `usage` 与 `cost`（通过 `message_id` 关联）。
- 查不到的 `trace_id` 返回业务码 `400`（与「会话不存在」一致，不新增 404 码）。
- 分页上限沿用现有约定；`group_by` 非法值返回 `400`。

### 9. 指标清单

固定以下序列，不再增加：

- `http_requests_total{method,route,status}`
- `http_request_duration_seconds{method,route}`（histogram）
- `agent_turns_total{status}`
- `agent_turn_duration_seconds`（histogram）
- `model_calls_total{agent,model,status}`
- `model_tokens_total{agent,model,kind}`，kind = prompt / completion / cached
- `model_call_duration_seconds{agent,model}`（histogram）
- `cost_micros_total{agent,model}`
- `tool_calls_total{name,status}`
- `tool_call_duration_seconds{name}`（histogram）
- Go runtime / process 默认指标

约束：标签里禁止 `session_id`、`user_id`、`trace_id`；`route` 用 Gin 路由模板（`/api/sessions/:id`），不用真实路径。

### 10. 配置

```yaml
telemetry:
  service_name: "eino-agent"
  retention_days: 30        # 0 = 永久保留
  otlp_trace_endpoint: ""   # 空 = 只落 SQLite，不导出

pricing:
  currency: CNY
  version: "2026-01"
  models:
    - name: deepseek-flash
      input_cache_hit: 0.025   # 元/百万 token
      input_cache_miss: 0.15
      output: 0.60
```

- 不加 `telemetry.enabled` 总开关；遥测始终开，数据量靠 `retention_days` 控制。
- `telemetry` 与 `pricing` 只走 YAML，不新增环境变量覆盖（与 `tools` 块一致）。
- `pricing` 缺省：全部 `unpriced`，启动打 warn。
- 填了 `pricing.models` 就必须有 `version`；模型名唯一、单价非负；`retention_days >= 0`；`otlp_trace_endpoint` 非空时必须是合法 http/https URL。非法值启动失败。
- OTLP 导出失败只记日志，不影响启动与请求。

### 11. 留存清理

- 启动时清理一次，之后每 24 小时清理。
- 删除 `started_at < now - retention_days` 的 `model_calls` 与 `spans`；`retention_days=0` 跳过。
- 清理结果记一条日志（删除行数）；失败只记日志。

### 12. 依赖

新增 Go 依赖（版本落地时写入 `go.mod`/`go.sum`）：

- `go.opentelemetry.io/otel`、`go.opentelemetry.io/otel/sdk`、`go.opentelemetry.io/otel/sdk/metric`
- `go.opentelemetry.io/otel/exporters/prometheus`
- `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp`
- `github.com/prometheus/client_golang`（由 exporter 带入）

不引入 Jaeger、Grafana、collector 服务；不引入新的数据库。

## Testing Decisions

### 什么算好测试

只断言外部可观察行为：HTTP/SSE 响应字段、`/metrics` 文本中的序列、SQLite 行与聚合结果、日志不泄漏。测试确定性：脚本化 fake 模型、临时 SQLite、临时工作区，不访问网络、不需要真实 Key、不需要 collector。

### 唯一集成接缝

沿用现有 HTTP/SSE 边界：真实路由、真实编排、真实 Agent 装配、真实 SQLite；fake ChatModel 需要补上 `ResponseMeta.Usage`（含 `CachedTokens`），并支持流式最后一块带用量。

### 单元测试

- 计价：缓存命中/未命中拆分、输出 token、四舍五入、负数夹 0、未定价、币种与版本快照。
- 配置校验：`version` 缺失、重复模型名、负价格、`group_by` 非法、OTLP URL 非法。
- span 树组装：父子关系、根 span、恢复时新 trace 同 turn。
- 留存：截止时间计算、0 = 不清理。

### 集成测试清单

1. 流式回合：`done` 带 usage/cost；`model_calls` 行数与内容正确；`spans` 有 HTTP→turn→agent→model→tool 的父子关系。
2. 非流式回合：响应带 usage/cost，与流式同口径。
3. 子 Agent：repo_analyzer 的模型调用归属 `agent=repo_analyzer`，成本计入同一 `turn_id`。
4. 审批中断 → 恢复：两段请求 trace 不同、`turn_id` 相同，`/api/sessions/:id/usage` 汇总为一条回合。
5. 幂等重放：不新增 `model_calls`/`spans` 行。
6. 未定价：不配 `pricing` 时 `unpriced=true`、`cost_micros` 为 NULL，对话仍成功。
7. `/metrics`：抓取到约定的序列，且不含 `session_id`/`trace_id` 标签。
8. `/api/traces/:id`：树结构正确；不存在的 ID 返回业务码 400。
9. `/api/cost/summary`：三种 `group_by` 的聚合正确。
10. 清理：插入过期行后执行清理，只删过期数据。
11. 失败隔离：注入会失败的 flush，对话仍成功且 `done` 正常返回。
12. 客户端断开：已发生调用仍落库，span 标记 cancelled。

### 门槛

- `go test ./...`、`go test -race ./...`、`go vet ./...` 通过。
- `scripts/coverage.sh` 核心包（agent、conversation、store、tool、httpx）仍不低于 80%，`telemetry` 同样不低于 80%。
- `scripts/e2e.sh` 增加断言：真实回合的 `done` 含 usage 与 cost；`/api/traces` 能查到该请求；`/metrics` 能抓到 `agent_turns_total`。

### 先例

- P1 的集成测试全部从 HTTP/SSE 边界进入，继续沿用。
- SQLite 模型与 `AutoMigrate` 沿用 `internal/store/store.go`。
- Eino 官方文档明确 `OnEndWithStreamOutput` 是流式 token 计费的落点，callback 写法参考 eino `adk/callback_integration_test.go`。

## Out of Scope

- 前端界面、trace 可视化页面、成本看板（后续单独做）。
- 配额、预算上限、超限拦截与计费扣款。
- 告警、SLO、Grafana dashboard、Jaeger 部署编排。
- 采样配置、跨进程/分布式追踪、OTel logs 与 profiling。
- 重新计价、价格表历史迁移、退款/账单对账。
- prompt/回复正文、工具参数与结果的追踪存储。
- 多用户归因与鉴权；仍固定 `demo-user`。
- Windows 支持。

## Further Notes

**已知限制**：

- 成本只覆盖模型 token，不覆盖工具执行与服务器资源。
- 进程崩溃会丢失当前回合尚未 flush 的遥测记录。
- 指标是单进程内存态，重启归零，多副本不共享。
- `/metrics` 无鉴权，与现有 API 一致（P1 无鉴权，默认只监听回环地址）。
- 恢复后的回合在 trace 列表里是两条记录（按 `turn_id` 才能合并），这是 ADR-0001 的直接后果。

**实施顺序**：先 01（表与计价），再 02（回调与 span），03（指标）与 04（接口）可并行，05（清理与隔离）随后，06（文档与验收）收尾。

**风险**：

- OTel Prometheus exporter 的指标命名会做 `.`→`_` 与 `_total` 后缀转换，落地时以实际抓取文本为准，必要时用 `WithNamespace` 统一前缀。
- Eino 回调的 RunInfo 在 ADK 注入场景下 `Component` 可能显示为 Agent，归因以 `RunInfo.Name` 为准，不依赖 Component。
- 流式用量的最后一块是空消息，只有 `ResponseMeta`；若某 provider 不返回 usage，记录为 0 并在 `status` 上保持 ok，不报错。
