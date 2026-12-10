# 05: e2e、令牌脚本、文档与 ADR-0009

**Spec:** [P9 JWT 鉴权与多用户分域](../spec.md)

**What to build:** 认证场景的端到端验证、本地令牌铸造脚本，以及 README/GLOSSARY/ADR 收尾与整体验收。

**Blocked by:** 03, 04

**Status:** open

- [ ] `scripts/jwt.sh <sub> [ttl-seconds]`：读 `AUTH_JWT_SECRET`，用 `python3 -I` 标准库（hmac/hashlib/base64/json）铸 HS256 令牌；不落盘、不打印密钥。
- [ ] `scripts/e2e.sh` 新增认证场景（复用场景 D 的隔离实例模式：独立端口 + 独立 SQLite）：
  - `AUTH_ENABLED=true`、`AUTH_JWT_SECRET=<32+ 随机串>` 启动；
  - 无令牌 `GET /api/sessions` → `code=401`；`GET /healthz` 无令牌 200；
  - 用户 A 令牌发起一次短对话成功；
  - 用户 B 令牌 `GET /api/sessions` 看不到 A 的会话；`GET /api/sessions/<A 的 id>` → 403；`GET /api/cost/summary` 中 `model_calls=0`；
  - 用户 A 的 `GET /api/cost/summary` 能看到自己刚产生的调用；
  - 原八场景不回归。
- [ ] `README.md`：「P1 不包含」移除「JWT 与多用户鉴权」；新增「鉴权与多用户」小节（`auth` 配置、`AUTH_JWT_SECRET`、Bearer 形态、公开路由、401 信封、`scripts/jwt.sh`、配额按用户分域、历史数据回填说明）；配额小节补「按用户独立计算」。
- [ ] `GLOSSARY.md`：补 **认证（Authentication）**、**令牌（JWT）**、**用户分域（User Scoping）** 词条（与现有术语表风格一致）。
- [ ] `docs/adr/0009-jwt-auth-and-user-scoping.md`：记录 D1–D7。
- [ ] 整体验收：`go test ./...`、`go vet`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全通过后置 spec `resolved` 并勾齐 Acceptance。

## Answer

## Comments
