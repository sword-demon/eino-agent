# 02: SSE 流式与回放事件

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 新增 `POST /api/chat/stream`，把同一轮对话以 SSE 事件流式输出：连接建立即发 `ready`，新建会话发 `session`，文本增量发 `delta`，成功结束发 `done`，失败发 `error`；每 15 秒心跳；成功运行把除心跳和 `delta` 之外的事件写入 assistant 消息的 `render_events`，供后续回放；客户端断开时取消运行。非流式接口保持可用。

**Blocked by:** 01（单轮对话走通）

**Status:** resolved

- [x] `POST /api/chat/stream` 返回 `text/event-stream`，响应头含 `no-cache`、`keep-alive`、`X-Accel-Buffering: no`；每个事件同时写 `event:` 行和带 `type` 字段的 JSON data。
- [x] 成功对话事件顺序为 `ready` → `session` → 至少一个 `delta` → `done`；每个事件写完立即 flush。
- [x] 心跳间隔可配置（默认 15 秒），心跳以 `ready` 且 `type=heartbeat` 发送；连接期间持续收到。
- [x] 模型或运行错误发送 `error`（code/message），不发送 `done`；流式接口 HTTP 状态仍为 200。
- [x] 成功后 assistant 消息的 `render_events` 包含 `session` 和 `done`，不包含 `delta` 与心跳；回放文本使用 assistant 消息 `content`。
- [x] 客户端断开后运行上下文被取消，Runner 与工具停止，未完成的 assistant 消息不写入。
- [x] 非流式 `/api/chat` 仍通过原测试；fake 模型集成测试断言事件顺序、`render_events` 和断开取消。

## Answer

实现并验证完成：

- `b1d4336 feat: stream chat over SSE with replay events` 新增 `POST /api/chat/stream`（`internal/httpx/stream.go`）：SSE 响应头、`ready`/`session`/`delta`/`done`/`error` 事件、可配置心跳，并把除 `delta` 与心跳外的事件写入 `render_events`；`26dca89 fix: harden SSE streaming lifecycle and tests` 加固生命周期、并发写入与错误路径。
- 客户端断开通过请求上下文取消 Runner，未完成的 assistant 消息不写入；事件顺序、回放、模型错误与断开取消由 `internal/httpx/chat_integration_test.go`、`internal/httpx/stream_test.go`、`internal/httpx/stream_errors_test.go` 覆盖。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
