# 03: main.go 装配与日志

**Spec:** [P8 模型自动重试与故障转移](../spec.md)

**What to build:** `cmd/server/main.go` 按配置构造重试与备用模型并装配到 Agent。

**Blocked by:** 01, 02

**Status:** ready-for-agent

- [ ] 主模型构造不变；`cfg.DeepSeek.MaxRetries > 0` 时构造 `agent.ModelRetryConfig(...)` 并 `logger.Info("model retry enabled", "max_retries", n)`。
- [ ] `cfg.DeepSeek.FallbackModel` 非空时，用 `fallback_base_url`/`fallback_api_key`（空则回退主配置）构造第二个 `openai.NewChatModel`，再 `agent.ModelFailoverConfig(...)` 并 `logger.Info("model failover enabled", "fallback_model", name)`；构造失败返回明确错误。
- [ ] 两者写入 `agent.Options{ModelRetry: ..., ModelFailover: ...}`。
- [ ] 关闭时保持现有行为（Options 零值 → 无重试层）。
- [ ] `go build ./...`、`go vet ./...` 通过。

## Answer

## Comments
