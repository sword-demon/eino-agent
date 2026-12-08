# 追踪以请求为单位、落在本地 SQLite

一个 HTTP 请求就是一次 **Trace**，请求 ID 直接复用为 W3C Trace ID（UUID 去掉横线正好 32 个 hex 字符；非 UUID 的客户端请求 ID 用其 SHA-256 前 16 字节派生，保证任意请求 ID 都能查回同一条 trace）；「回合」是跨请求的业务单位，中断与恢复共用同一个 `turn_id`（即检查点 ID），因此一个回合可能对应两条 trace。追踪用 OTel SDK 产生 span，默认经自定义 SpanProcessor 落 SQLite，OTLP 导出到 Jaeger 是可选配置、默认关闭。

## Considered Options

- **Trace = 回合（恢复复用原 trace ID）**：查询更直观，但必须把 trace ID 随审批/检查点持久化，且与信封里现有的 `trace_id`（请求 ID）语义冲突。
- **必须部署 Jaeger**：语义最标准，但把本地可运行性绑在外部服务上，违背仓库"clone 下来就能跑、curl 验收"的前提。
- **自研 span 表、不引 OTel**：依赖最少，但丢掉 trace/span 标准语义，以后接任何后端都要重做。

## Consequences

- 恢复后的成本按 `turn_id` 聚合，不按 trace；trace 页面看到的是单个请求的半段执行，需要同时按 turn 查询才能看到全貌。
- `/metrics` 与追踪共用一套 OTel API；换后端只改 exporter 配置。
- span 只存元数据（模型、token、成本、工具名、状态），不存 prompt 或回复正文。
- **只有 `/api/chat`、`/api/chat/stream`、`/api/chat/resume` 建 span**，其余接口只计 HTTP 指标。「请求即 trace」适用于会开启回合的请求；其余请求不产生 trace。
- **HTTP 根 span 与回合 span 分两次写**。handler 在写响应之前就 flush 回合，而根 span 必须带上最终状态码（`http.response.status_code`，5xx 时 `eino.status=error`），所以中间件在 `c.Next()` 之后才 `End()` 它，并按同一 trace ID 补写一次 `spans`。回合批次落库成功后才补写，补写失败只记日志。代价：两次写之间进程崩溃会让该 trace 缺根 span——接受，不做补偿，与「崩溃丢失未 flush 回合」同一取舍。
