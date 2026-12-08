# 06: 文档、E2E 与验收

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 更新 README、`config.yaml`、`.env.example` 与验收脚本，让 P2 的能力可被发现、可复现；扩展 `scripts/e2e.sh` 和覆盖率门槛，完成整体验收。

**Blocked by:** 03, 04, 05

**Status:** resolved

- [x] README 增加「可观测性与成本」章节：trace ID / turn ID 约定、价格表与未定价、`/metrics` 抓取示例、成本与 trace 查询示例、已知限制（崩溃丢记录、单进程指标、恢复拆两条 trace）。
- [x] 把「配额与成本记录」「OTel/Trace」从「P1 不包含」列表移除；「配额（预算上限）」保留为不做。
- [x] `config.yaml` 增加带注释的 `telemetry` 与 `pricing` 示例；`.env.example` 说明这两块只走 YAML、不受环境变量覆盖。
- [x] `scripts/e2e.sh` 增加断言：真实回合 `done` 含 usage/cost；`/api/traces` 能查到该请求；`/metrics` 能抓到 `agent_turns_total` 与 `cost_micros_total`。
- [x] `scripts/coverage.sh` 把 `telemetry` 纳入核心包 80% 门槛。
- [x] 手工清单补一条：配置价格表后发起一次分析，核对 SQLite `model_calls` 的 token/成本与响应中的数值一致；不配价格表时为 `unpriced`。
- [x] `go test ./...`、`go test -race ./...`、`go vet ./...`、`./scripts/coverage.sh` 全绿；E2E 在真实 Key 下通过。

## Answer

文档与验收完成，生产代码无需改动：

- **README.md** 新增整节「## 可观测性与成本」（插在「三个验收场景」之前），子节：
  - *Trace ID 与 Turn ID*：trace ID = 请求 ID——响应信封的 `trace_id` 与 `X-Request-ID` 响应头都是**原始请求 ID**，32 hex 原样当 W3C trace ID，其他形式 SHA-256 派生后才落库，所以只有 32 位十六进制的请求 ID 才满足「信封值 == `spans.trace_id`」（不要求是合法 UUID），而 `/api/traces/:trace_id` 两种形式都接受（查询时按同规则归一）；turn ID = 检查点 ID；恢复共享 turn ID 但产生两条 trace，按 `turn_id` 合并；只有三个 chat 路由产生 span，`/metrics` 与 `/healthz` 既不计指标也不落 span，其他接口只计 HTTP 指标；建 turn 前失败的请求根 span 会被丢弃、查不到。
  - *价格表与未定价*：写出公式 `cost_micros = round(cached × input_cache_hit + (prompt − cached) × input_cache_miss + completion × output)`、单位「元/百万 token ≡ 微元/token」、`price_version` 快照、改价必须同步改版本号、unpriced 不阻断、聚合 `unpriced` 语义、YAML 示例、启动警告文案。
  - *指标*：10 个固定指标的类型与标签表格（`agent_turn_duration_seconds` 无标签，`http_request_duration_seconds` 只有 `method`/`route`，`tool_call_duration_seconds` 只有 `name`——按 `internal/telemetry/metrics.go` 实际记录修正）、`curl` 抓取示例、Prometheus `scrape_configs` 示例、`route` 用模板与 `method` 白名单说明。
  - *查询成本与 trace*：`/api/sessions/:id/usage`、`/api/cost/summary`（`group_by` 白名单 + RFC3339 时间窗）、`/api/traces`（`session_id` 必填、默认 20 上限 100）、`/api/traces/:trace_id` 的 curl 示例与错误语义（`invalid group_by`、`invalid from`、`trace not found`）。
  - *留存与 OTLP*：启动清一次 + 每 24h、`0` = 永久保留、失败只记日志。
  - *已知限制（可观测性）*：成本只覆盖模型 token、崩溃丢未 flush 记录（HTTP 根 span 是回合结束后补写的）、指标单进程内存态、`/metrics` 无鉴权、恢复拆两条 trace、无告警/Grafana/采样、改价不回溯。
  - 其他小节同步：配置小节新增「`telemetry` 与 `pricing` **只能**在 config.yaml 里配置，没有环境变量」；HTTP API 表格补 5 行（usage、cost summary、traces、trace detail、`/metrics`）；「自动化脚本」断言列表补可观测性一条并说明临时配置来源；手工清单补第 5 条成本核对（`sqlite3` 查 `model_calls` 的 token/`cost_micros`/`price_version`，再清空价格表验证 NULL + `unpriced:true` 且请求仍成功）；核心包列表补 `egress` 与 `telemetry`；「已知限制」加一条指向可观测性限制。
  - 「P1 不包含」：删掉「配额与成本记录」与「OTel/Trace」，保留并加粗「**配额（预算上限拦截）**」。告警、Grafana 与采样只作为可观测性自身的已知限制记录，不单列为 P1 之外的规划项。
- **config.yaml**：在 `tools` 之后、`logging` 之前新增 `telemetry:`（`service_name: "eino-agent"`、`retention_days: 30`、`otlp_trace_endpoint: ""`）与 `pricing:`（`currency: "CNY"`、`version: ""`、`models: []` + 注释掉的 `deepseek-flash` 三价示例），每项都有中文注释说明单位与改价规则。
- **.env.example**：末尾追加注释段，说明这两块只从 `config.yaml` 读取、没有环境变量覆盖，以及要改哪两个键。
- **scripts/e2e.sh**：
  - 从 `./config.yaml` 派生临时配置到 `$TMP/config.yaml`，用 awk 剥掉原 `telemetry`/`pricing` 两块后追加固定块（`pricing.version: "e2e"` + 当前模型的三价），再 `export CONFIG_PATH`。**原因**：未定价调用不产生 `cost_micros_total` 序列，默认配置 `models: []` 下该断言必然失败。模型名解析顺序 `DEEPSEEK_MODEL` 环境变量 → `.env` 的 `DEEPSEEK_MODEL`（`DEEPSEEK_MODEL=` 与 `export DEEPSEEK_MODEL=` 两种写法都认）→ `config.yaml` 的 `deepseek.model` → `deepseek-flash`。
  - 场景 A 的 `post_stream` 多传一个响应头文件（`curl -D`），从中取 `X-Request-ID` 作为这次请求的请求 ID——SSE 的 `done` 事件不带 trace ID，这是唯一能把「请求」和「trace」对上的入口。
  - 场景 A 的 `done` 断言加两条：`cost.unpriced` 必须为 false、`cost.amount_micros > 0`。
  - `/api/traces` 断言：除 `code`/非空/字段完整/`status=="ok"` 外，**用请求 ID 反查 trace**——按 `telemetry.TraceIDFor` 的同一规则换算（32 hex 原样、其他 SHA-256 取前 16 字节），再断言 items 里存在该 `trace_id`。只断言「会话里有 trace」证明不了请求与 trace 的关联。倒序断言改为把 `started_at`（RFC3339Nano，Go 会裁掉小数尾零）解析成时间后比较，而不是比字符串。
  - `/metrics` 断言从 `grep -q '^agent_turns_total'` 换成内嵌 python3：解析样本为 `name{labels} -> value`，`total(prefix)` 累加所有匹配序列；断言 `agent_turns_total` 合计 ≥ 1 且有 `status="ok"` 序列、`cost_micros_total` 合计 > 0 且有 `model="<E2E_MODEL>"` 序列、存在 `model_tokens_total{` 序列。
- **scripts/coverage.sh** 无需改动：`CORE` 集合在 02 阶段就已包含 `eino-agent/internal/telemetry`，`THRESHOLD = 80.0`。

验证（全部实际运行）：

- `go vet ./...` 干净。
- `go test ./...` → 500 passed / 10 packages；`go test -race ./...` → 500 passed / 10 packages。
- `./scripts/coverage.sh` → 全绿：telemetry 87.4%、httpx 83.5%、agent 89.6%、conversation 85.7%、store 87.9%、egress 93.4%、tool 83.0%（config 85.6% 非核心）。
- `bash -n scripts/e2e.sh` 通过；派生配置用 `yaml.safe_load` 解析出 12 个顶层键，`pricing`/`telemetry` 值正确；用该配置真实启动服务，启动日志**没有** `no pricing configured` 警告，并打印 `pruned telemetry`。
- `./scripts/e2e.sh` 在真实 Key 下通过：`PASS: 三个验收场景与可观测性断言通过`。

## Comments

### 第 1 轮 code review 后补的修正（同一 ticket 内）

- README 三处表述纠偏：开篇「每个请求都会落一条 trace」→ 只有三个对话接口；`trace_id`/`X-Request-ID`/`spans.trace_id` 三者同值的说法 → 前两者是原始请求 ID、落库值可能经过派生，`/api/traces/:trace_id` 两种形式都接受；「其余接口只计入 HTTP 指标」→ 排除 `/metrics` 与 `/healthz`（既不计指标也不落 span）。
- README 消息分页一行补 assistant 消息的 `usage`/`cost`；「P1 不包含」删掉误加的告警/Grafana/采样（它们已作为可观测性自身的已知限制记录）；价格示例旁注明数值仅演示格式。
- 回填 ticket 03（勾选、Answer、`Status: resolved`），使 ticket 06 的 `Blocked by: 03, 04, 05` 自洽。本 effort 没有 `map.md`，`docs/agents/issue-tracker.md` 的 map 步骤不适用。

### 第 2 轮 code review 后补的修正

按 `internal/telemetry`、`internal/conversation` 的实际实现逐条核对文档后修正：

- `README.md` 开篇：补「幂等重放除外」——`beginTurn` 命中已存结果时在 `internal/conversation/service.go:208-210` / `:463-465` 直接回放，早于 `startTurn`，不产生 trace。
- `README.md` Trace ID 小节：把「只有 UUID 形式才满足信封值 == `spans.trace_id`」改为「32 位十六进制即可」，与 `parseTraceID`（`internal/telemetry/tracing.go:33-48`，任意 32 hex 原样采用）一致。
- `README.md` 留存与 OTLP 小节：导出失败是**按批次**各记一条 `otlp trace export failed`，与 `loggingExporter.ExportSpans`（`internal/telemetry/exporter.go:21-28`）一致。
- `README.md` 成本查询小节：补 `/api/cost/summary` 的 `model_calls` / `unpriced_calls` 字段（spec §8:207 要求，DTO 在 `internal/dto/telemetry.go:52-69`）。
- `README.md` 目录：补 `internal/telemetry/`。
- `GLOSSARY.md` 的 **Trace ID** 条目：原文「与发起该请求的请求 ID 同值」与 ADR-0001、`parseTraceID` 冲突，改为「32 位十六进制原样同值，其他形式取 SHA-256 前 16 字节派生」。
