# P8 模型自动重试与故障转移

Status: resolved

## Problem Statement

README 的「P1 不包含」里一直挂着「模型自动重试与故障转移」，它是 Agent 能力清单上最后一块与**可靠性**相关的拼图。当前 `cmd/server/main.go` 构造的是裸 `openai.NewChatModel`，任何一次瞬时故障都会直接变成用户可见的失败：

1. **瞬时故障即失败**：DeepSeek 返回 429（限流）、5xx（过载）或连接被重置时，整轮对话直接报错。本仓库的 e2e 就多次因供应商 522 瞬断而假红。
2. **没有备用模型**：主模型整体不可用时（下线、区域故障），服务完全不可用，哪怕同一供应商还有另一个可用模型。
3. **重试无节制地重试是错的**：400（参数错）、401/403（Key 错）重试只会浪费配额和时间；`context.Canceled`（用户断开）重试更是错误行为。所以需要**错误分类**，而不是「失败就重试」。

## Solution

用 Eino ADK v0.9.23 原生的 `ModelRetryConfig` + `ModelFailoverConfig`，只做「配置透传 + 错误分类策略」，不自写装饰器：

- **重试**（`internal/agent/retry.go`）：`ModelRetryConfig(maxRetries)` 返回 ADK 配置，`ShouldRetry` 按错误类型决策——429/5xx/网络错误可重试，其余 4xx、`context.Canceled`、ctx 已取消不重试。退避用 ADK 默认（指数 + 抖动，base 100ms、上限 10s）。
- **故障转移**：`ModelFailoverConfig(fallback)` 返回 ADK 配置，`ShouldFailover` 与 `ShouldRetry` 共用同一套可重试判定；`GetFailoverModel` 返回备用模型实例。
- **透传**：`agent.Options` 新增 `ModelRetry` / `ModelFailover` 两个字段，装配时写到主 Agent 与全部子 Agent 的 `adk.ChatModelAgentConfig`，四条链路行为一致。
- **配置**：`deepseek.max_retries`（默认 2，0 = 关闭重试）、`deepseek.fallback_model`（空 = 关闭故障转移）、`deepseek.fallback_base_url` / `deepseek.fallback_api_key`（空则复用主配置）；对应 `DEEPSEEK_*` 环境变量。
- **装配**（`cmd/server/main.go`）：主模型照旧；配置了 `fallback_model` 时用同一套 OpenAI 兼容构造器建备用模型，日志明确记录「retry enabled (n)」「failover enabled (model)」。

## User Stories

1. 作为服务使用者，我希望供应商偶发 429/5xx 时对话自动重试并成功，而不是看到一条红色错误。
2. 作为服务使用者，我希望主模型整体不可用时自动切到备用模型，对话仍能完成。
3. 作为代码学习者，我希望看到「哪些错误该重试、哪些不该」的判定写在一处可读的函数里，而不是散落在调用点。
4. 作为运维者，我希望重试次数、备用模型都能通过 `config.yaml` / 环境变量调整，默认值保守可用。
5. 作为代码学习者，我希望从日志与遥测里能看出「这次调用重试了几次 / 切了模型」。

## Decisions

- **D1 用 ADK 原生重试/故障转移，不自写装饰器**：v0.9.23 的 `ChatModelAgentConfig` 已提供 `ModelRetryConfig` / `ModelFailoverConfig`，并且处理了大量细节（被拒绝尝试不发事件、流式先消费后决策、`WillRetryError` 不进历史、`RetryExhaustedError` 包装）。自写装饰器只会重新实现这些边界且更容易错。ponytail 阶梯第 5 级：已装依赖解决。
- **D2 错误分类集中在 `isRetryable`**：`*openai.APIError.HTTPStatusCode` 为 429 或 ≥500 → 可重试；其余 4xx → 不重试；`context.Canceled` 与 `ctx.Err() != nil` → 永不重试；非 `APIError` 的网络/IO 错误 → 可重试。流开始后的错误来自 go-openai：`*goai.RequestError`（非 JSON 错误体）带 `HTTPStatusCode`，按同一套分类；`*goai.APIError` 的 `HTTPStatusCode` 是 `json:"-"`，流内解析恒为 0，因此 mid-stream 错误一律不重试。重试与故障转移共用同一个判定，避免两处策略漂移。
- **D3 备用模型 = 同一 OpenAI 兼容协议下的另一个模型**：默认复用主 `base_url`/`api_key`（DeepSeek 的 `deepseek-chat` / `deepseek-reasoner` 等），可选 `fallback_base_url`/`fallback_api_key` 覆盖以支持跨供应商。`fallback_model` 为空即完全不启用故障转移，不引入空转配置。故障转移次数固定 1（只有一个备用模型，多次调用 `GetFailoverModel` 无意义）。
- **D4 流式重试的可见性语义如实记录**：ADK 在流式下先消费完整条流再决策，失败尝试的部分 delta 可能已推给客户端；重试成功后客户端会看到「前一段残片 + 完整回答」。这是 ADK 的既定语义，不额外做前端去重；在 README 说明。
- **D5 遥测按尝试记录**：每次尝试都会经过模型回调，因此一次重试会产生多条 `model_calls`。这是可观测性的正确行为（能看到失败尝试），不做合并。
- **D6 默认开启重试（2 次），默认关闭故障转移**：重试是无副作用的纯可靠性提升；故障转移需要用户显式提供备用模型，空配置时保持原行为。

## Acceptance

- [x] `internal/config`：`deepseek.max_retries`（默认 2、≥0 校验）、`fallback_model`、`fallback_base_url`、`fallback_api_key` 四个字段 + `DEEPSEEK_*` env 覆盖 + 单元测试。
- [x] `internal/agent`：`ModelRetryConfig` / `ModelFailoverConfig` 构造器与 `isRetryable` 分类；`Options.ModelRetry` / `Options.ModelFailover` 透传到主 Agent 与全部子 Agent；单元测试覆盖 429/500 重试、400/401 不重试、`context.Canceled` 不重试、耗尽后 failover。
- [x] `cmd/server/main.go`：按配置构造重试/故障转移并装配；日志记录启用状态与备用模型名。
- [x] 集成测试：`httptest` 假 OpenAI 供应商，验证「首次 500 → 重试成功」「400 不重试」「重试耗尽 → 切备用模型成功」。
- [x] `go test ./...`、`go vet`、`./scripts/coverage.sh` 通过；`./scripts/e2e.sh` 八场景不回归。
- [x] README 移除「无模型自动重试/故障转移」；新增小节说明重试分类、配置与流式可见性；GLOSSARY 补词条；ADR-0008 记录 D1–D6。

## Out of Scope

- 熔断器、半开探测、跨供应商健康检查（ADK 无原生支持，YAGNI）
- 重试预算/全局配额联动（重试会额外消耗 token，但按次计费的配额语义另议）
- 按 Agent 分别配置重试策略（主/子 Agent 共用一套）
- 前端对「重试中」状态的可视化（SSE 已有事件，前端属另一阶段）
- 流式失败尝试 delta 的去重/回滚（D4）
