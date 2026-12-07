# 03: 会话、历史与画像

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 用户能列出、查看、分页浏览和软删除自己的会话；会话标题在首条消息后自动生成；第二轮对话会把最近 20 条 user/assistant 历史带入模型；用户可以 upsert 画像，画像进入系统提示词。消息分页返回 `render_events`，支持回放。

**Blocked by:** 02（SSE 流式与回放事件）

**Status:** resolved

- [x] `GET /api/sessions` 只返回 demo 用户未删除的会话，默认 20 条、最大 100 条，返回 `has_more` 与下一页偏移。
- [x] `GET /api/sessions/:id` 返回会话详情；`GET /api/sessions/:id/messages` 默认 50 条、最大 200 条，返回 `role`、`content`、`render_events`、`created_at`、`has_more`。
- [x] `DELETE /api/sessions/:id` 执行软删除；列表和详情不再返回该会话，消息仍保留在数据库。
- [x] 新会话标题由首条用户消息生成并截断到合理长度；`session` 事件和会话列表都能看到标题。
- [x] 同一会话第二次请求时，发送给模型的历史包含第一轮 user 与 assistant 内容；最多 20 条，tool 消息不进入历史。
- [x] 请求中的 `profile` 按 `user_id` upsert 到 profiles 表；下一次请求的系统提示词包含画像关键字段（测试只断言关键片段）。
- [x] 会话列表、详情、消息分页、软删除、历史裁剪、画像均有集成测试；`go test ./...` 通过。

## Answer

实现并验证完成：

- `d58f87a feat: add session history and profiles` 新增 `internal/httpx/sessions.go` 及 store/conversation 支持：会话列表（默认 20、最大 100）、详情、消息分页（默认 50、最大 200）、软删除、首条消息生成标题、最近 20 条 user/assistant 历史、按 `user_id` upsert 画像并注入系统提示词。
- 列表/详情/分页/软删除/标题/历史裁剪/画像由 `internal/httpx/sessions_integration_test.go`、`internal/conversation/service_test.go`、`internal/store/store_test.go` 覆盖。
- 验证（2026-12-08）：`go test ./...` 235 个测试通过；`go vet ./...` 通过。
