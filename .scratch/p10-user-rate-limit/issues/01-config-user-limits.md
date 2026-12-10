# 01: 限流配置增加用户维度

**Spec:** [P10 按用户限流](../spec.md)

**What to build:** `rate_limit` 增加 `user_rps` / `user_burst`（默认 0 = 按字段继承 `rps` / `burst`），环境变量 `RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST` 覆盖；负数启动失败；`RateLimitOptions` 暴露同样的字段并提供继承解析，供中间件取有效值。

**Blocked by:** 无

**Status:** resolved

- [x] `config.RateLimitConfig` 增加 `UserRPS float64`（`user_rps`）与 `UserBurst int`（`user_burst`），默认 0，不改变既有默认行为。
- [x] `RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST` 解析失败或为负时启动失败，错误信息带变量名；`RATE_LIMIT_*` 既有三项行为不变。
- [x] `validateRateLimit` 在 `rate_limit.enabled=true` 时拒绝负数（`user_rps < 0`、`user_burst < 0`）；`rate_limit.enabled=false` 时整块惰性、不报错；是否生效另由 `auth.enabled` 决定（D3）。
- [x] `httpx.RateLimitOptions` 增加 `UserRPS` / `UserBurst`，并提供 `(RateLimitOptions) userLimits() (rps float64, burst int)`：0 值分别继承 `RPS` / `Burst`，继承后与配置校验一致（>0）。
- [x] 单元测试：YAML 默认值、env 覆盖、负值报错、`userLimits` 的「都设 / 只设一项 / 都不设」三种组合。

## Answer

**配置**：`internal/config/config.go` 的 `RateLimitConfig` 增加 `UserRPS`（`user_rps`）与 `UserBurst`（`user_burst`），默认值都是 0（`setDefaults`），所以不配置时行为与 P9 一致。`RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST` 在 `applyEnv` 里解析，解析失败由 `envFloat` / `envInt` 带上变量名返回（非数字一律启动失败）。负值校验只看 `rate_limit.enabled`：开启时 env 负值返回 `RATE_LIMIT_USER_RPS must not be negative` 这类带变量名的错误，YAML 负值由 `validateRateLimit` 报字段名（`rate_limit user_rps ...`）；关闭时两种来源都惰性——值原样保留，启动不报错，与 `rps`/`burst` 的既有处理一致。

**选项与继承**：`internal/httpx/ratelimit.go` 的 `RateLimitOptions` 增加 `UserRPS` / `UserBurst`，`(RateLimitOptions).userLimits()` 按字段继承：0 取 `RPS`/`Burst`，否则取自己的值。继承放在这里而不是 `cmd/server` 或 `config`，因为测试直接构造 `Deps`，解析点必须贴着中间件。`cmd/server/main.go` 只透传两个新字段。

**测试**：`internal/config/config_test.go` 补默认值（0/0）、env 覆盖（1.5/3）、负值与非法 env（带变量名）、YAML 负值在 `enabled=true` 时被 `validateRateLimit` 拒绝、`enabled=false` 时负值可加载；`internal/httpx/ratelimit_user_internal_test.go` 覆盖 `userLimits` 的「都设 / 只设一项（两个方向）/ 都不设」。

**验证**：

```
$ go test ./internal/config/ -run "RateLimit|EnvOverrides|Defaults"
ok  eino-agent/internal/config

$ go test ./internal/httpx/ -run "UserLimits"
ok  eino-agent/internal/httpx
```

## Comments

