# 01: 单轮对话走通

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 从零启动一个本地 Go 服务：配置、结构化日志、优雅退出、SQLite 和 DeepSeek 模型接入就位；用户 POST 一条消息到非流式对话接口，主 Agent 返回完整回答，服务把会话和两条消息写入 SQLite。此时还没有 SSE、工具、子 Agent 和审批。

**Blocked by:** None (can start immediately)

**Status:** resolved

- [x] `go run ./cmd/server` 在配置合法时启动；`GET /healthz` 返回 200；`GET /api/version` 返回版本与构建信息。
- [x] 缺少 `DEEPSEEK_API_KEY`、模型名为空、工作区非法或数据库路径不可写时，启动立即失败并指出具体配置项。
- [x] `.env.example` 包含全部环境变量且 Key 留空；`.env` 被 `.gitignore` 忽略；日志和错误中不出现 Key 明文。
- [x] `POST /api/chat` 返回统一响应 `{code, message, data, trace_id}`，`data` 含 `session_id`、`message_id`、完整 `content`；`trace_id` 等于请求 ID。
- [x] 成功调用后在 SQLite 中创建 1 个 session、1 条 user 消息、1 条 assistant 消息；assistant 消息只在运行成功后写入。
- [x] 模型调用失败时返回非 0 业务错误码（500/10000），不写入 assistant 消息；user 消息保留。
- [x] 收到 SIGINT/SIGTERM 后停止接收新请求，最多等待 10 秒退出。
- [x] fake ChatModel 集成测试覆盖成功与模型错误两条路径，不访问真实网络、不需要真实 Key；`go test ./...` 通过。

## Answer

实现并验证完成：

- `8fe69ef feat: add single-turn chat core loop` 搭起配置加载与校验、结构化日志、SQLite 存储、DeepSeek 模型接入、`POST /api/chat` 统一响应信封与 `trace_id`；`c9b4404 fix: address ticket 01 review findings` 补齐配置失败提示、assistant 消息写入时机与响应信封细节。
- `cmd/server/main.go:169` 使用 `signal.NotifyContext` 监听 SIGINT/SIGTERM，并在配置的超时内优雅退出。
- 成功与模型失败路径、会话与消息持久化、trace_id、健康检查由 `internal/httpx/chat_integration_test.go`、`internal/config/config_test.go`、`internal/conversation/service_test.go`、`internal/store/store_test.go` 覆盖。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
