# 05: e2e、令牌脚本、文档与 ADR-0009

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 认证场景的端到端验证、本地令牌铸造脚本，以及 README/GLOSSARY/ADR 收尾与整体验收。

**Blocked by:** 03, 04

**Status:** resolved

- [x] `scripts/jwt.sh <sub> [ttl-seconds]`：读 `AUTH_JWT_SECRET`，用 `python3 -I` 标准库（hmac/hashlib/base64/json）铸 HS256 令牌；不落盘、不打印密钥。
- [x] `scripts/e2e.sh` 新增认证场景（复用场景 D 的隔离实例模式：独立端口 + 独立 SQLite）：
  - `AUTH_ENABLED=true`、`AUTH_JWT_SECRET=<32+ 随机串>` 启动；
  - 无令牌 `GET /api/sessions` → `code=401`；`GET /healthz` 无令牌 200；
  - 用户 A 令牌发起一次短对话成功；
  - 用户 B 令牌 `GET /api/sessions` 看不到 A 的会话；`GET /api/sessions/<A 的 id>` → 403；`GET /api/cost/summary` 中 `model_calls=0`；
  - 用户 A 的 `GET /api/cost/summary` 能看到自己刚产生的调用；
  - 原八场景不回归。
- [x] `README.md`：「P1 不包含」移除「JWT 与多用户鉴权」；新增「鉴权与多用户」小节（`auth` 配置、`AUTH_JWT_SECRET`、Bearer 形态、公开路由、401 信封、`scripts/jwt.sh`、配额按用户分域、历史数据回填说明）；配额小节补「按用户独立计算」。
- [x] `GLOSSARY.md`：补 **认证（Authentication）**、**令牌（JWT）**、**用户分域（User Scoping）** 词条（与现有术语表风格一致）。
- [x] `docs/adr/0009-jwt-auth-and-user-scoping.md`：记录 D1–D7。
- [x] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved` 并勾齐 Acceptance。

## Answer

**令牌脚本**：`scripts/jwt.sh` 只依赖 `python3 -I` 标准库，读 `AUTH_JWT_SECRET` 铸 HS256 令牌，输出到 stdout，不落盘、不回显密钥。e2e 用 `secrets.token_hex(32)` 每次生成临时密钥，只传给 auth 实例与脚本。

**场景 J**：独立端口 + 独立 SQLite 起第三个实例，断言链为「无令牌 401 → `/healthz` 公开（`wait_ready` 本身即无令牌探活）→ A 的令牌完成一次对话 → A 列表含该会话、B 列表为空 → B 单查该会话 403 → A 成本报表 `model_calls>=1`、B 为 0」。成本断言在 `done` 事件之后发起，此时 `flushTurn` 已落库。

**验收中发现的真实缺陷（测试脚手架）**：第一次跑出的 `PASS` 是假的——场景 J 的断言块写成

```bash
python3 - ... <<'PY' ||
  fail "..."
```

heredoc 把换行后的 `fail` 吞进了 Python 输入，Python 以 `IndentationError` 退出，而失败分支根本没执行，脚本继续打印 PASS。修正为同一行 `<<'PY' || fail "..."` 后，先用假 JSON 单独验证断言逻辑，再重跑完整 e2e，九场景真实通过。

**文档**：README 新增「鉴权与多用户」（配置表、公开路由、401 语义、`scripts/jwt.sh` 示例、用户分域四条）；配额小节改 `scope="user"` 并说明按用户独立计算；「已知限制」「P1 不包含」「目录」同步更新；`config.yaml` 与 `.env.example` 补 `auth` 示例；GLOSSARY 新增 `### Identity & Access` 三条词条；ADR-0009 记录 D1–D7。

**结果**：`go test ./...` 736 passed；`go vet` 干净；`./scripts/coverage.sh` 全 core 包 ≥80%（auth 100%、httpx 83.8%、store 86.9%）；`./scripts/e2e.sh` 九场景 PASS。

## Comments
