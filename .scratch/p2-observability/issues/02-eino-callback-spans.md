# 02: Eino 回调埋点与 trace 落库

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 新建 `internal/telemetry` 的 Recorder：以 `adk.WithCallbacks` 注入的 handler 采集 agent / model / tool 三层生命周期，构建 span 树（HTTP → turn → agent → model/tool），回合内累积、回合结束用一个 SQLite 事务写入 `model_calls` 与 `spans`；trace ID 取请求 ID（UUID 去横线 → OTel TraceID），turn ID 取检查点 ID；OTLP 导出为可选配置。

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] `telemetry.New` 构造 TracerProvider（自定义 SpanProcessor 落 SQLite）、价格表、span 缓冲；`otlp_trace_endpoint` 非空时追加 OTLP batch exporter，为空时零外部依赖；导出失败只记日志。
- [ ] `pricing` 缺省时启动打 warn（全部按未定价记录），不阻断启动。
- [ ] `StartTurn(ctx, attrs)` / `FlushTurn(ctx)`：开始/结束回合 span；flush 批量写模型调用与 span，`message_id` 在可用时回填；flush 失败只记日志并返回错误给调用方记录。
- [ ] `CallbacksFrom(ctx)` 返回 handler；`agent` 的 `runOptions(ctx)` 追加 `adk.WithCallbacks(...)`；agent/model/tool 的 OnStart/OnEnd/OnError 正确开闭 span，`OnEndWithStreamOutput` 从流末尾空消息读 usage。
- [ ] 采集内容只有元数据：模型名、Agent 名、工具名、token、耗时、状态、错误；不落 prompt、回复正文、工具参数或结果。
- [ ] `conversation` 的 Chat/ChatStream/Resume 接入回合边界；恢复复用审批记录的检查点 ID 作为 `turn_id`，产生新 `trace_id`；中断时先 flush 再返回，恢复后追加同一 `turn_id`。
- [ ] 客户端断开时已发生调用照常落库，turn/agent span 标记 `cancelled`；幂等重放不新增行。
- [ ] 集成测试：流式/非流式回合产生正确的 `model_calls` 行与 span 父子关系；子 Agent 归属 `agent=repo_analyzer`；中断+恢复两 trace 同 turn；fake 模型带 usage。
- [ ] `go test ./...`、`go test -race ./...`、`go vet ./...` 通过；`telemetry` 覆盖率不低于 80%。

## Answer
