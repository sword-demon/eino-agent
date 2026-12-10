# 04: 文档、命名规范与 ADR-0012

**Spec:** [P12 容器化与 CI](../spec.md)

**What to build:** README 补容器运行与命名规范，收掉 P1 清单里的「容器化与 CI/CD」，并写 ADR-0012。

**Blocked by:** 02, 03

**Status:** resolved

- [x] README `## 前置条件`：Go 版本与 `go.mod` 对齐（1.26+）；「无需 Docker」改为「二进制/`go run` 不需要 Docker；也可以只用 Docker」的准确说法。
- [x] README `## 快速开始` 后新增 `### 用 Docker Compose 启动`：`cp .env.example .env` → 填 Key → `docker compose up -d` → `curl :8088/healthz`；说明 `./data` 不用了（数据在命名卷）、`./workspace` 仍挂载、`config.yaml` 只读挂载、改配置后 `docker compose restart server`；给出 `docker compose logs -f server`、`docker compose down`（数据保留）、`docker compose down -v`（连数据删除）与容器内 `eino-agent-tokenctl` 用法。
- [x] README 新增 `## 命名规范`（或并入容器小节）：一张表列 Compose 项目 / 镜像 / 容器 / 网络 / 数据卷 / 镜像内二进制 / Compose 变量（`EINO_AGENT_IMAGE`、`EINO_AGENT_PORT`），并写明「配置键与 `SERVER_`/`AUTH_` 等 env 前缀是域前缀，不随资源前缀变化」。
- [x] README `## 已知限制`：把 :635 附近「届时用 docker-compose 编排」改为「已提供 `docker-compose.yml`」；补一条容器限制（单实例、数据在命名卷、镜像不含 `.env`、`terminal_exec` 依赖镜像内 `/bin/sh`）。
- [x] README `## P1 不包含`：移除「容器化与 CI/CD」，追加「容器化与 CI 已随 P12 落地（见「用 Docker Compose 启动」）」，其余未交付项（React 前端、审批弹窗、etcd 热更新、Windows）保持。
- [x] README `## 目录`：补 `Dockerfile`、`docker-compose.yml`、`.dockerignore`、`.github/workflows/`，并补上此前漏掉的 `scripts/jwt.sh`。
- [x] README 容器小节补两条运维提醒：`env_file` 长语法要求 **Docker Compose ≥ 2.24**（本机 v5 与 GitHub runner 都满足）；`docker compose config` 会把 `.env` 里的真实 `DEEPSEEK_API_KEY` 打进输出，只做校验用 `config --quiet`、别把输出贴进工单/日志。
- [x] `scripts/coverage.sh` 失败时不再静默：`go test` 输出落到临时文件，失败时原样打到 stderr 再退出（`cover.out` 位置与 80% 门槛逻辑不变）。
- [x] README `## 测试与质量门槛`：说明 CI 默认跑 build/vet/test/race/coverage + 镜像冒烟，e2e 走手动 workflow。
- [x] `GLOSSARY.md`：新增 `### Deployment` 小节，加「**容器镜像（Container Image）**」与「**Compose 项目（Compose Project）**」两条（三行格式 + `_Avoid_`），写明 `eino-agent` 前缀规则的出处指向 ADR-0012。
- [x] `docs/adr/0012-containerization-and-ci.md`：14–22 行，`## Considered Options`（D1–D7）+ `## Consequences`；README 容器小节引用它。
- [x] `spec.md` 的 Acceptance 全部勾选后把 `Status:` 改为 `resolved`。
- [x] `go build ./...`、`go vet ./...`、`go test ./...`、`./scripts/coverage.sh` 复跑通过；说明 e2e 是否需要重跑（本阶段只新增根目录文件，不改任何 Go 代码路径）。

## Answer

**文档（没有改任何 Go 代码）**：

- `README.md`：`## 前置条件` 改为 Go 1.26+（与 `go.mod` 对齐）、「二进制/`go run` 不需要 Docker；也可以只用 Docker」；`## 快速开始` 之后新增 `### 用 Docker Compose 启动`（`cp .env.example .env` → `docker compose up -d` → `curl /healthz`，容器内四项 env 覆盖表、`./data` 不再使用、`./workspace` 读写挂载、`config.yaml` 只读挂载、改配置后 `docker compose restart server`、`logs -f`、`down` / `down -v`、容器内 `eino-agent-tokenctl` 用法）；新增 `## 命名规范`（Compose 项目 / 镜像 / 服务 / 容器 / 网络 / 数据卷 / 镜像内二进制 / 两个插值变量的表格，并写明配置键与 `SERVER_`/`AUTH_` 前缀是域前缀、不随资源前缀变化）；`## 已知限制` 把「届时用 docker-compose 编排」改为「`docker-compose.yml` 已提供，但只编排单副本」，并新增一条容器限制（单实例、数据在命名卷、镜像不含 `.env`、`terminal_exec` 依赖镜像内 `/bin/sh`、Linux 宿主 `./workspace` 需归 uid 10001）；`## P1 不包含` 移除「容器化与 CI/CD」并追加 P12 收账；`## 目录` 补 `Dockerfile`、`.dockerignore`、`docker-compose.yml`、`.github/workflows/`，并补上此前漏掉的 `scripts/jwt.sh`；`## 测试与质量门槛` 补 CI 说明（默认门槛 + 手动 E2E workflow）。评审后另补两处运维提醒：容器小节写明 `env_file` 长语法要求 **Docker Compose ≥ 2.24**，以及 `docker compose config` 会把 `.env` 里的真实 Key 打进输出、只做校验要用 `config --quiet`。
- `GLOSSARY.md`：新增 `### Deployment` 小节与「**容器镜像（Container Image）**」「**Compose 项目（Compose Project）**」两条词条（三行格式 + `_Avoid_`），命名规则指向 `docs/adr/0012-containerization-and-ci.md`。
- `docs/adr/0012-containerization-and-ci.md`：21 行，`## Considered Options`（D1–D7）+ `## Consequences`；README 的 Compose 小节与命名规范都引用它。

**验证（真实输出）**：

```
$ go build ./... && go vet ./...
build: ok / vet: clean

$ go test ./... -count=1        # 本机 TZ=Asia/Shanghai，17:30 CST
ok  	eino-agent/cmd/server
ok  	eino-agent/cmd/tokenctl
ok  	eino-agent/internal/agent
ok  	eino-agent/internal/auth
ok  	eino-agent/internal/config
ok  	eino-agent/internal/conversation
ok  	eino-agent/internal/egress
ok  	eino-agent/internal/httpx
ok  	eino-agent/internal/mcp
ok  	eino-agent/internal/rag
ok  	eino-agent/internal/report
ok  	eino-agent/internal/skill
ok  	eino-agent/internal/store
ok  	eino-agent/internal/telemetry
ok  	eino-agent/internal/tool

$ ./scripts/coverage.sh
coverage gate passed: all core packages >= 80%
```

`internal/httpx` 此前在 UTC+8 傍晚会红，原因是测试夹具用了本地时间；本轮已把夹具改成 UTC，见下方 Comments。

**e2e 是否需要重跑**：不需要。本阶段只新增根目录文件（`Dockerfile`、`.dockerignore`、`docker-compose.yml`、`.github/`）与文档，唯一改动的 Go 文件是测试夹具 `internal/httpx/quota_integration_test.go`（`time.Now()` → `time.Now().UTC()`，不触达生产路径）；`scripts/e2e.sh` 的内容未变，它读的是 `config.yaml`/`.env`，两者也未改。

## Comments

**验证中发现的测试夹具问题（已修，不是生产缺陷）**

`internal/httpx` 的 `TestQuotaStatusEnabledWithUsage` 在 UTC+8 傍晚会红，原因只在测试夹具：

- **复现**：`go test ./internal/httpx -run TestQuotaStatusEnabledWithUsage -count=1`；本机 17:xx CST 失败，`TZ=UTC` 通过。在 `git worktree add /tmp/head-check HEAD`（aa6ac65）里同样复现，与 P10/P11/P12 改动无关。
- **根因**：该用例用 `base := time.Now().Add(-time.Hour)` 造数据，带本地偏移；`model_calls.started_at` 被驱动按写入值原样存成文本，而查询边界是 `query.From.UTC()` / `query.To.UTC()`（`internal/store/telemetry.go:333,336`），SQLite 逐字节比较会忽略偏移。当本地墙钟 ≥ UTC 墙钟（UTC+8 的 16:00 之后），当日行被判在窗口外，断言读到 0。
- **影响面**：仅限测试夹具——UTC+8 傍晚跑 `go test ./internal/httpx` 会红。**生产不受影响**：写入侧本来就是 UTC（`internal/telemetry/handler.go:235` 的 `state.started.UTC()`、`internal/telemetry/spans.go:95` 的 `span.StartTime().UTC()`），所以 `/api/quota`、配额拦截与 `DeleteTelemetryBefore` 的保留清理都正常。
- **修法**：夹具改成 `base := time.Now().UTC().Add(-time.Hour)`（同文件兄弟用例本来就是 UTC），已在本轮修掉；修后 17:30 CST 跑 `go test ./... -count=1` 与 `./scripts/coverage.sh` 全绿。
