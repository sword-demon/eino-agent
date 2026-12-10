# 04: e2e 场景、文档与 ADR-0010

**Spec:** [P10 按用户限流](../spec.md)

**What to build:** e2e 新增场景 K（认证开启的独立实例，用户名桶 burst=2），断言「用户 A 第三次请求 429、用户 B 仍 200、指标 `rate_limit_rejected_total{scope="user"}`=1」；README / GLOSSARY / config.yaml / .env.example 同步，并写 ADR-0010。

**Blocked by:** 02, 03

**Status:** resolved

- [x] `scripts/e2e.sh`：新起独立实例（`E2E_RATELIMIT_PORT=$((PORT + 3))`，独立 `SQLITE_PATH` 与日志，沿用 `wait_ready`），配置 `AUTH_ENABLED=true` + 随机 32 字节密钥，`rate_limit.rps/burst` 放宽（如 100/100）、`user_rps=0.01`、`user_burst=2`。
- [x] 场景 K 用 `GET /api/sessions` 打点（不消耗模型调用）：用户 A 前两次 200、第三次 `code=429` 且 `Retry-After` 非空；同轮用户 B 仍 200；`/metrics` 断言 `rate_limit_rejected_total{scope="user"}` = 1。
- [x] 场景 K 的失败信息带实际响应体，便于定位；最终 `PASS` 文案的场景计数同步（现为「九个验收场景」，改为实际数量）。
- [x] README：配置表（`RATE_LIMIT_USER_RPS` / `RATE_LIMIT_USER_BURST`）、限流段（两层语义、继承规则、429 与配额的区分）、鉴权小节补「限流按用户」一条、自动化脚本列表补场景 K、已知限制补「用户桶是单实例内存态」、P1 收账补 P10。
- [x] `GLOSSARY.md`：新增「**限流（Rate Limit）**」词条（三行格式 + `_Avoid_`），`用户分域` 补限流维度，`Quota` 词条的 `Rate Limit` 裸英文改为指向新词条。
- [x] `config.yaml` / `.env.example`：按 `auth` 块的注释风格加 `user_rps` / `user_burst` 与对应环境变量注释。
- [x] `docs/adr/0010-per-user-rate-limit.md`：14–22 行，`## Considered Options`（D1–D5）+ `## Consequences`，不新增索引文件；README 限流段引用该 ADR。
- [x] `go test ./...`、`go vet ./...`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全绿。

## Answer

**e2e 场景 K**（`scripts/e2e.sh`）：第四个隔离实例（`E2E_RATELIMIT_PORT=$((PORT + 3))`、独立 `SQLITE_PATH`/日志、沿用 `wait_ready`），环境变量 `AUTH_ENABLED=true` + 随机 32 字节密钥 + `RATE_LIMIT_RPS=100`/`BURST=100`（IP 桶放宽）+ `RATE_LIMIT_USER_RPS=0.01`/`USER_BURST=2`。用 `GET /api/sessions` 打点，不消耗模型调用：用户 A 前两次 `code=0`、第三次 `code=429` 且 `message=rate limit exceeded`；`Retry-After` 用 `grep -qi '^retry-after: *[0-9]'` 断言；同轮用户 B 仍 `code=0`；`/metrics` 断言 `rate_limit_rejected_total{scope="user"} 1`。失败信息带实际响应体与响应头（`k-a3.json` / `k-a3.headers`）。`cleanup` 增加 `RATELIMIT_PID` 与失败时的 `ratelimit-server.log` 尾部；脚本头部与最终 `PASS` 文案从「九个」改为「十个验收场景」。

**文档**：

- `README.md`：配置表补 `RATE_LIMIT_USER_RPS`/`RATE_LIMIT_USER_BURST`（0 = 继承）；「HTTP API」限流段重写为两层语义（顺序、继承规则、429 与配额的区分、`rate_limit_rejected_total{scope}`、引用 `docs/adr/0010-per-user-rate-limit.md`）；「鉴权与多用户」的「多用户分域」补一条按用户限流；「自动化脚本」补场景 J 与场景 K；「已知限制」补用户桶是单实例内存态、容量随活跃用户增长且无硬上限；「P1 不包含」补 P10 收账。
- `GLOSSARY.md`：新增 **限流（Rate Limit）** 与 **用户桶（User Bucket）** 词条（三行格式 + `_Avoid_`），放在 `### Safety & Control` 末尾；**用户分域** 补限流维度；**Quota（配额）** 里的裸英文 `Rate Limit` 改为指向 **限流**。
- `config.yaml`：`rate_limit` 块按 `auth` 块的注释风格加 `user_rps`/`user_burst`（含「0 = 继承」「仅 auth 开启时生效」「负数启动失败」）。
- `.env.example`：补 `RATE_LIMIT_USER_RPS`/`RATE_LIMIT_USER_BURST` 两行注释示例。
- `docs/adr/0010-per-user-rate-limit.md`：21 行，`## Considered Options`（D1–D5）+ `## Consequences`，无索引文件。

**验证**：

```
$ go build ./... && go vet ./...          # 干净
$ go test ./...                           # 全绿
$ go test -race ./internal/httpx           # ok 7.5s
$ ./scripts/coverage.sh                    # httpx 84.0%，telemetry 86.8%，gate passed
$ ./scripts/e2e.sh
== 场景 A … 场景 J：JWT 鉴权与用户隔离
== 场景 K：按用户限流
PASS: 十个验收场景与可观测性断言通过
```

## Comments

