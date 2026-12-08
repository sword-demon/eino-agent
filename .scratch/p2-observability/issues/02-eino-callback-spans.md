# 02: Eino 回调埋点与 trace 落库

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 新建 `internal/telemetry` 的 Recorder：以 `adk.WithCallbacks` 注入的 handler 采集 agent / model / tool 三层生命周期，构建 span 树（HTTP → turn → agent → model/tool），回合内累积、回合结束用一个 SQLite 事务写入 `model_calls` 与 `spans`；trace ID 取请求 ID（UUID 去横线 → OTel TraceID），turn ID 取检查点 ID；OTLP 导出为可选配置。

**Blocked by:** 01

**Status:** resolved

- [x] `telemetry.New` 构造 TracerProvider（自定义 SpanProcessor 落 SQLite）、价格表、span 缓冲；`otlp_trace_endpoint` 非空时追加 OTLP batch exporter，为空时零外部依赖；导出失败只记日志。
- [x] `pricing` 缺省时启动打 warn（全部按未定价记录），不阻断启动。
- [x] `StartTurn(ctx, attrs)` / `FlushTurn(ctx)`：开始/结束回合 span；flush 批量写模型调用与 span，`message_id` 在可用时回填；flush 失败只记日志并返回错误给调用方记录。
- [x] `CallbacksFrom(ctx)` 返回 handler；`agent` 的 `runOptions(ctx)` 追加 `adk.WithCallbacks(...)`；agent/model/tool 的 OnStart/OnEnd/OnError 正确开闭 span，`OnEndWithStreamOutput` 从流末尾空消息读 usage。
- [x] 采集内容只有元数据：模型名、Agent 名、工具名、token、耗时、状态、错误；不落 prompt、回复正文、工具参数或结果。
- [x] `conversation` 的 Chat/ChatStream/Resume 接入回合边界；恢复复用审批记录的检查点 ID 作为 `turn_id`，产生新 `trace_id`；中断时先 flush 再返回，恢复后追加同一 `turn_id`。
- [x] 客户端断开时已发生调用照常落库，turn/agent span 标记 `cancelled`；幂等重放不新增行。
- [x] 集成测试：流式/非流式回合产生正确的 `model_calls` 行与 span 父子关系；子 Agent 归属 `agent=repo_analyzer`；中断+恢复两 trace 同 turn；fake 模型带 usage。
- [x] `go test ./...`、`go test -race ./...`、`go vet ./...` 通过；`telemetry` 覆盖率不低于 80%。

## Answer

## Answer

实现并验证完成：

- 新增 `internal/telemetry`：`Recorder`（TracerProvider + 自定义 SQLite SpanProcessor + 可选 OTLP batch exporter）、`StartTurn`/`FlushTurn`、`CallbacksFrom`；trace ID 取请求 ID（UUID 去横线；非 UUID 用 SHA-256 派生，ADR-0001 已同步），turn ID 取检查点 ID，恢复前后一致。
- `internal/agent`：`runOptions` 与 `ResumeWithParams` 都注入 `adk.WithCallbacks`，恢复段同样被追踪。
- `internal/httpx`：`requestIDMiddleware` 把请求 ID 与 recorder 放进 request context；`Deps.Recorder` 可选，未配置时服务行为不变。
- `internal/conversation`：Chat/ChatStream/Resume 统一走 `startTurn`/`flush`，兜底 defer 保证中断、错误、客户端断开都会落库；`message_id` 在成功回合回填。
- 回调 handler 按 `RunInfo.Component` 只识别 ChatModel / Tool / Agent（图里的 Lambda 也会传 `[]*schema.Message`，不能靠入参类型判断）；模型用量取自流末尾空消息的 `ResponseMeta.Usage`，写入时按价格快照计价。
- 流式回调的流拷贝改为**异步消费**（同步读会阻塞 Eino 把流交还给 Agent，导致 delta 全部延迟到生成结束）；flush 前等待阅读器完成，超时 2s 放弃。
- Agent span 不在 `OnEnd` 立即结束（Eino 在交出事件迭代器时就触发 OnEnd），而是跟随事件迭代器到关闭，因此 duration 覆盖整段运行；运行上下文被取消时标记 `cancelled`。
- 新增测试：请求 ID→trace ID（含非 UUID）、turn→agent→model→tool 父子关系、子 Agent 归属、流式用量、未定价/失败调用、取消后仍落库、幂等重放不重复、恢复同 turn 新 trace、流式回调不阻塞。
- 验证（本地）：`go test ./...`、`go test -race ./...`、`go vet ./...` 全绿；`telemetry` 覆盖率 81.9%；浏览器端/HTTP 根 span 留给 ticket 03（trace 树当前从 turn 开始）。

已知限制：并发请求若故意复用同一个 `X-Request-ID`，两条 trace 的 span 会混在同一批次；默认自动生成 UUID，不受影响。
