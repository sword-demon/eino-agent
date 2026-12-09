# 模型重试与故障转移使用 ADK 原生配置

P8 把 P1 清单里最后一块可靠性拼图落地：`cmd/server/main.go` 原本构造裸 `openai.NewChatModel`，一次 429/5xx/连接重置就直接变成用户可见的失败，e2e 也曾因供应商 522 瞬断假红。裁决为**只做配置透传 + 错误分类**，不自写装饰器——Eino ADK v0.9.23 的 `ChatModelAgentConfig` 已带 `ModelRetryConfig` / `ModelFailoverConfig`。

## Considered Options

- **ADK 原生重试/故障转移 vs 自写 `model.BaseModel` 装饰器**：ADK 已处理被拒绝尝试不发事件、流式先消费后决策、`WillRetryError` 不进历史、`RetryExhaustedError` 包装等边界；自写只会重新实现且更容易错（D1）。
- **错误分类集中在一个 `isRetryable` vs 重试与故障转移各写一份**：两份策略必然漂移。429 与 ≥500 可重试，其余 4xx 不重试，`context.Canceled` 与已取消的 ctx 永不重试，非 API 错误的网络/IO 错误可重试（D2）。判定要认三种错误类型：eino-ext 的 `*openai.APIError`（只在 `Generate`/`Stream` 创建期转换，带状态码）、go-openai 的 `*goai.RequestError`（非 JSON 错误体，带状态码）与 `*goai.APIError`（流开始后的 chunk 错误）。`*goai.APIError.HTTPStatusCode` 是 `json:"-"`，流内解析时恒为 0，因此 mid-stream 错误一律不重试——无法证明它是瞬时故障。
- **`http.Client.Timeout` 与 ctx 取消必须分开判**：客户端超时表现为 `*url.Error`，其 `Is` 匹配 `context.DeadlineExceeded`，所以不能把 DeadlineExceeded 一律判为「不可重试」，只认 `ctx.Err() != nil`（D2）。
- **包装顺序 failover（外）→ retry（内）**：`ShouldFailover` 因此收到 `*RetryExhaustedError`，其 `Unwrap()` 返回的是 `ErrExceedMaxRetries`，必须显式读 `.LastErr` 才能看到真实错误再分类。
- **备用模型 = 同一 OpenAI 兼容协议下的另一个模型 vs 第二个供应商适配器**：默认复用主 `base_url`/`api_key`（DeepSeek 的 `deepseek-chat` 等），可选 `fallback_base_url`/`fallback_api_key` 覆盖以支持跨供应商；`fallback_model` 为空即完全不启用（D3）。
- **默认开重试、默认关故障转移**：重试是无副作用的纯可靠性提升；故障转移需要用户显式提供备用模型，空配置保持原行为（D6）。

## Consequences

- **流式可见性如实保留**：ADK 在流式下先消费完整条流再决策，失败尝试的部分 delta 可能已推给客户端；重试成功后客户端会看到「前一段残片 + 完整回答」。不额外做前端去重（D4）。
- **遥测按尝试记录**：每次尝试都过模型回调，一次重试产生多条 `model_calls`——失败尝试也应可见，不做合并（D5）。
- **故障转移次数固定 1**：只配一个备用模型，多轮切换无意义。
- **退避用 ADK 默认**：指数 + 抖动，base 100ms、上限 10s，`BackoffFunc` 留 nil。
- **重试额外消耗 token**，且不计入配额校验的预算预估；按次计费的配额语义另议（Out of Scope）。
