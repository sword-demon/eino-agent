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
