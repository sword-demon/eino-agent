# viper 文件 watch + SIGHUP 实现可热更字段

P13/P14 收掉前端和 Mermaid；服务侧尚有一个运维痛点：修改 `config.yaml` 必须重启，所有 SSE 长连接与进行中审批会被中断。`viper v1.21` 和 `fsnotify v1.9` 已在 `go.mod`，零新依赖即可实现热更。

## Considered Options

- **viper 实例提升为进程级**：`load()` 里的局部 viper 在返回后就 GC，无法挂 `WatchConfig`；改为在 `config.Watch(ctx, onChange)` 内维护长生命周期实例（D1）。
- **限流用 `atomic.Pointer[tokenBucketLimiter]`**：`newRateLimitMiddleware` 读指针而非值，`replace()` 原子换入新 limiter；存量桶令牌归零，与重启语义一致（D2）。
- **配额用 `atomic.Pointer[QuotaGate]`**：`Service.quota` 由指针改为原子指针，`SetQuotaGate` 用 `Store`（D3）。
- **价格表在 `Recorder` 增加 `atomic.Pointer[PriceTable]`**：`Turn.summary()` 读最新指针，`SetPriceTable` 供 onChange 调用；不改 OTel 管道（D4）。
- **日志级别用 `slog.LevelVar`**：`newLogger` 返回 `*slog.LevelVar`；onChange 时 `levelVar.Set(newLevel)`，不换 handler，不产生新 goroutine（D5）。
- **不可热更字段显式跳过**：onChange 收到 `sqlite.path`/`server.addr`/`auth`/`cors`/`workspace.root` 有变化时 `logger.Warn` 并跳过，不静默生效（D6）。
- **`agent.max_iterations` 和模型参数按"下次回合读"**：本轮只热更限流/配额/日志/价格，agent 参数记为下一步（D7）。

## Consequences

- **SIGHUP 和文件 watch 共用同一 `reloadFn`**：降低分支分叉，测试只需覆盖一条路径。
- **存量限流桶归零**：replace 后所有 per-key 令牌计数重置；文档化为"与重启一致"。
- **race-free**：`atomic.Pointer` 读写不需要额外锁；`go test -race` 通过。
- **不可热更字段有显式 Warn**：防止运维误以为改 `auth.jwt_secret` 对在途令牌生效。
- **env 仍然优先于文件**：被 env 钉住的字段改文件无效，日志点名并提示 `file values shadowed by environment variables`；e2e 场景 M 因此把初始速率写进临时 config。
- **没有用户桶也能重载**：`auth.enabled=false` 时 `Replace` 跳过 nil 的用户桶，不会 panic。
