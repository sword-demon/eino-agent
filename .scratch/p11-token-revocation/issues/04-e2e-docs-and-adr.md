# 04: e2e 场景、文档与 ADR-0011

**Spec:** [P11 令牌吊销](../spec.md)

**What to build:** e2e 新增场景 L 验证真实吊销链路；README / GLOSSARY / ADR-0011 同步，并修正「服务不提供…吊销」的过期表述。

**Blocked by:** 02, 03

**Status:** resolved

- [x] `scripts/e2e.sh`：场景 J 之后新增场景 L（约 1062 行前），独立实例 `E2E_REVOKE_PORT=$((PORT + 4))`、独立 `SQLITE_PATH="$TMP/revoke-agent.db"` 与日志，`AUTH_ENABLED=true` + 随机 32 字节密钥；`go build -o "$TMP/tokenctl" ./cmd/tokenctl`，`REVOKE_PID` 登记进 cleanup 循环与失败日志。
- [x] 场景 L 断言（只用 `GET /api/sessions`，不调模型）：用户 A 的令牌吊销前 `code=0`；`tokenctl revoke-token "$TOKEN_A"` 后同一令牌 `code=401` 且带 `WWW-Authenticate: Bearer`；用户 B 的令牌仍 `code=0`。
- [x] 场景 L 断言用户级吊销：用户 C 的旧令牌先 `code=0`；`tokenctl revoke-user user-c` 后旧令牌 `code=401`；重新用 `scripts/jwt.sh user-c` 铸新令牌（`iat` 晚于 cutoff）`code=0`。
- [x] 场景 L 断言指标：`/metrics` 含 `auth_rejected_total{reason="revoked"} 2`；同时确认 `reason="missing"`/`reason="invalid"` 未被误计（可选）。
- [x] 最终 `PASS` 文案的场景计数同步为实际数量（含 L）。
- [x] README：鉴权小节补「令牌吊销」段（两张表、`iat` 语义、`tokenctl` 用法示例、失败语义 500）；:320 与已知限制 :602 的「不提供…吊销」改为「服务不签发/刷新令牌，吊销由 `tokenctl` 本地执行」；`### 自动化脚本` 补场景 L；`## P1 不包含` 追加 P11 收账；`## 目录` 补 `cmd/tokenctl`。
- [x] `GLOSSARY.md`：`### Identity & Access` 新增「**吊销（Revocation）**」词条（令牌哈希黑名单 + 用户 cutoff，三行格式 + `_Avoid_`），并修订「认证」词条里「不签发、刷新或吊销」的表述。
- [x] `docs/adr/0011-token-revocation.md`：14–22 行，`## Considered Options`（D1–D8）+ `## Consequences`，README 鉴权小节引用它。
- [x] `spec.md` 的 Acceptance 全部勾选后把 `Status:` 改为 `resolved`。
- [x] `go test ./...`、`go vet ./...`、`./scripts/coverage.sh`、`./scripts/e2e.sh` 全绿。

## Answer

**e2e 场景 L**（`scripts/e2e.sh`，插在场景 J 之后、K 之前）：第五个隔离实例（`E2E_REVOKE_PORT=$((PORT + 4))`、`SQLITE_PATH="$TMP/revoke-agent.db"`、独立日志），`AUTH_ENABLED=true` + 随机 32 字节密钥；脚本内 `go build -o "$TMP/tokenctl" ./cmd/tokenctl`，`REVOKE_PID` 登记进 cleanup 与失败日志。断言链：

1. 用户 A 的令牌吊销前 `code=0` → `tokenctl revoke-token "$TOKEN_L_A"` → 同一令牌 `code=401` + `message=authentication required` + `WWW-Authenticate: Bearer`，用户 B 仍 `code=0`；
2. 用户 C 的旧令牌先 `code=0` → `sleep 1.1`（cutoff 是秒级，D5）→ `tokenctl revoke-user user-c` → 旧令牌 `code=401`，重新用 `scripts/jwt.sh user-c` 铸的新令牌 `code=0`；
3. `/metrics` 断言 `auth_rejected_total{reason="revoked"} 2`。

只用 `GET /api/sessions` 打点，不调模型。最终 `PASS` 文案改为「十一个验收场景」。

**文档**：

- `README.md`：「鉴权与多用户」开头改为「不提供登录、签发或刷新；吊销由 `cmd/tokenctl` 本地执行」，新增 `### 令牌吊销`（两张表、`iat` cutoff 与秒级语义、`tokenctl` 四条用法示例、退出码、401 与 500 的失败语义、`auth_rejected_total{reason}`）；已知限制改为「服务不签发、刷新令牌；吊销只能在本机用 `tokenctl` 执行」；自动化脚本补场景 L；`## P1 不包含` 追加 P11 收账；`## 目录` 补 `cmd/tokenctl/`，并把 `internal/auth/`、`internal/store/` 的说明补上新职责。
- `GLOSSARY.md`：`### Identity & Access` 新增「**吊销（Revocation）**」词条（三行格式 + `_Avoid_`），「认证」词条从「不签发、刷新或吊销」改为「校验签名/`exp`/`sub`，再查一次吊销，不签发、不刷新」。
- `docs/adr/0011-token-revocation.md`：22 行，`## Considered Options`（D1–D8）+ `## Consequences`；README 鉴权小节用相对路径 `docs/adr/0011-token-revocation.md` 引用。
- 无新增配置项：`config.yaml` / `.env.example` 未改（吊销表在同一个 SQLite 里，`tokenctl` 复用 `SQLITE_PATH`）。

**验证**：

```
$ go build ./... && go vet ./...          # 干净
$ go test ./...                           # 全绿（含 cmd/tokenctl）
$ go test -race ./internal/httpx           # ok 8.2s
$ ./scripts/coverage.sh                    # httpx 84.3%、store 86.5%、telemetry 86.5%，gate passed
$ ./scripts/e2e.sh
== 场景 J：JWT 鉴权与用户隔离
== 场景 L：令牌吊销
== 场景 K：按用户限流
PASS: 十一个验收场景与可观测性断言通过
```

本机无 `EMBEDDING_API_KEY`，脚本按既有规则切到本地 mock embedding（设计内降级，不是回归）。

## Comments
