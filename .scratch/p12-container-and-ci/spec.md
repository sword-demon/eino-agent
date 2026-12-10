# P12 容器化与 CI

Status: resolved

## Problem Statement

README 的「P1 不包含」里始终留着「容器化与 CI/CD」（README:645），前置条件还写着「无需 Docker」（README:31）。当前要跑起服务只有 `go run ./cmd/server` 一条路，带来四个具体缺口：

1. **没有可复现的运行环境**：Go 1.26 工具链、`ca-certificates`、`/bin/sh`（`terminal_exec` 依赖 `sh -c`，`terminal_sandbox.go:36-38`）、时区数据都要手工准备；换一台机器就得重来。
2. **没有编排**：数据落在 `./data`、工作区落在 `./workspace`，没有卷语义、没有重启策略、没有健康检查，`docker stop` 默认 10s 与 `shutdown_timeout=10s` 正好相等（config.yaml:3），SSE 长连接会被硬切。
3. **没有任何自动化门槛**：`go test`/`vet`/`coverage.sh` 全靠人记得跑；仓库里没有 `.github/`，也没有任何 CI 配置。
4. **没有命名约定**：镜像、容器、网络、卷一旦引入就会出现 `agent`、`server`、`eino` 等自造名字，与 module 名 `eino-agent`、telemetry `service_name=eino-agent` 漂移。

## Solution

用一套以 **`eino-agent`** 为统一前缀的资源名，把服务装进单个 Compose 项目，并用 GitHub Actions 固化质量门槛：

- **镜像**：多阶段构建 `golang:1.26-alpine` → `alpine:3.22`，`CGO_ENABLED=0`（SQLite 纯 Go），非 root 用户 `eino-agent`（uid 10001），镜像内两个二进制 `eino-agent-server` / `eino-agent-tokenctl`，自带 `HEALTHCHECK`。
- **编排**：`docker-compose.yml` 单服务 `server`，命名卷 `eino-agent-data` 挂 `/data`，宿主 `./workspace` 挂 `/workspace`，`config.yaml` 只读挂 `/app/config.yaml`，密钥只经 `.env`/env 注入；`stop_grace_period: 30s`。
- **配置**：容器内用 env 覆盖 `SERVER_ADDR=0.0.0.0:8088`、`SQLITE_PATH=/data/agent.db`、`WORKSPACE_ROOT=/workspace`、`CONFIG_PATH=/app/config.yaml`，`config.yaml` 本身不改。
- **CI**：`CI` workflow 跑 build / vet / test / race / 覆盖率门槛，并构建镜像 + 起容器打 `/healthz` + `compose config` 校验；真实模型的 e2e 单独放在 `workflow_dispatch` 的 `E2E` workflow，靠 secret 守门，不进入默认流水线。

## User Stories

1. 作为新加入的开发者，我 `cp .env.example .env`、填 Key、`docker compose up -d` 就能访问 `/healthz`，不需要本机装 Go。
2. 作为运维者，我能从镜像 label 与 `/api/version` 看到同一个版本号，从 `docker compose ps` 看到容器健康状态。
3. 作为运维者，我需要吊销令牌时直接 `docker compose exec server eino-agent-tokenctl revoke-token …`，不必再在宿主装第二个二进制。
4. 作为维护者，任何推送与 PR 都会跑 build/vet/test/覆盖率与镜像构建，失败即拦下；需要跑真实 e2e 时手动触发专用 workflow。
5. 作为代码学习者，我希望所有容器资源名都能一眼看出属于本项目，且命名规则只有一张表。

## Decisions

- **D1 统一前缀 `eino-agent`（kebab-case）**：与 module 名、telemetry `service_name`、仓库目录名一致。资源名固定为：Compose 项目 `eino-agent`、镜像 `eino-agent/server:<tag>`、容器 `eino-agent-server`、网络 `eino-agent-net`、数据卷 `eino-agent-data`、镜像内二进制 `eino-agent-server` / `eino-agent-tokenctl`；Compose 插值变量只用 `EINO_AGENT_IMAGE` / `EINO_AGENT_PORT` 两个。**配置键与既有 env 前缀（`SERVER_`/`AUTH_` 等）不改**，它们是「域前缀」，与资源前缀不冲突。
- **D2 运行镜像用 alpine，不用 scratch/distroless**：`terminal_exec` 直接 `exec "sh" -c`（terminal_sandbox.go:36-38），`bwrap` 沙箱探测也依赖常规目录布局；alpine 提供 `/bin/sh`、busybox `wget` 与时区数据，`HEALTHCHECK` 不需要额外装 curl。`CGO_ENABLED=0` + `-trimpath` + `-s -w`。
- **D3 版本注入走 `-ldflags -X`**：`cmd/server/main.go` 已有可覆盖的 `version`/`commit`/`builtAt` 包级变量（main.go:36-39），镜像构建与 CI 用 `--build-arg` 传值，同时写入 OCI label 与 `/api/version`，两处同源。
- **D4 配置与密钥的边界**：镜像 `COPY config.yaml`，容器内 `CONFIG_PATH` 显式指过去；Compose 再把宿主 `./config.yaml` 只读挂到同一路径，便于改配置不重建镜像。`.env` **不进镜像**（`.dockerignore` 排掉），只通过 `env_file` 注入；`.env` 缺失不阻塞 `docker compose config`（`env_file` 用 `required: false`）。
- **D5 卷语义**：`eino-agent-data` 命名卷挂 `/data`（SQLite，含 WAL）；`./workspace` 以读写方式挂 `/workspace`（`skills/` 要在里面，配置校验会 `MkdirAll`，只读会启动失败）。宿主端口默认只绑 `127.0.0.1`，与 README 现有的本地定位一致。
- **D6 退出与健康**：镜像自带 `HEALTHCHECK`（`wget` 打 `/healthz`，端口从 `SERVER_ADDR` 解析）；Compose 设 `stop_grace_period: 30s`，覆盖默认 10s 与 `shutdown_timeout` 相等的问题；`restart: unless-stopped`，日志 `json-file` 10m×3 轮转，`no-new-privileges` + `cap_drop: ALL`。
- **D7 CI 分两层**：`ci.yml` 在 `push`（`main`）/`pull_request`/`workflow_dispatch` 跑 `go build`、`go vet`、`go test -count=1`、`go test -race -count=1`、`./scripts/coverage.sh`，外加镜像构建、容器冒烟（假 Key，只打 `/healthz` 与 `eino-agent-tokenctl list`）与 `docker compose config --quiet`；`e2e.yml` 只 `workflow_dispatch`，用 `secrets.DEEPSEEK_API_KEY` 守门跑 `./scripts/e2e.sh`（真实模型，不进默认流水线）。
- **D8 明确不做**：镜像推送（GHCR/Docker Hub）、多架构构建、K8s/Helm、TLS 终止与反向代理、多副本与 Redis、Windows 容器；CI 不缓存 Go 之外的镜像层（用 setup-go 自带缓存即可）。

## Acceptance

- [x] `Dockerfile` + `.dockerignore`：多阶段构建、`CGO_ENABLED=0`、非 root、双二进制、OCI label、`HEALTHCHECK`；`.dockerignore` 排除 `.git`/`.env`/`data`/`workspace`/`.scratch`/`cover.out`/根二进制。
- [x] `docker-compose.yml`：`name: eino-agent`，单服务 `server`，`eino-agent-data` / `eino-agent-net` 显式命名，`env_file` 可选、端口/env/挂载/健康/重启/日志/退出宽限齐全；`docker compose config --quiet` 通过。
- [x] `.github/workflows/ci.yml` 与 `.github/workflows/e2e.yml`：动作版本固定、Go 版本取 `go.mod`、e2e 有 secret 守门；`actionlint` 无告警。
- [x] 本地实测：`docker build` 成功；`docker run` 起容器后 `/healthz` 返回 `{"status":"ok"}`、`/api/version` 的 `version` 等于 `--build-arg`；`eino-agent-tokenctl list` 在容器内可执行；`docker compose up -d` → `ps` 显示 healthy → `down` 干净退出。
- [x] 文档：README 前置条件（Go 1.26+、Docker 可选）、新增「用 Docker Compose 启动」与「命名规范」、已知限制（docker-compose 语气）、P1 收账移除「容器化与 CI/CD」、目录树补 `Dockerfile`/`docker-compose.yml`/`.github/workflows`；`GLOSSARY.md` 补容器相关词条；`docs/adr/0012-containerization-and-ci.md`（14–22 行）。
- [x] 既有门槛不回归：`go build ./...`、`go vet ./...`、`go test ./...`、`./scripts/coverage.sh` 全绿（本机 17:30 CST 实测 16 个包全绿、覆盖率门槛通过；此前 UTC+8 傍晚的红灯是 `TestQuotaStatusEnabledWithUsage` 的测试夹具用了本地时间，已修，见 issue 04 的 Comments）；`./scripts/e2e.sh` 不因本阶段改动而需要重跑（仅当根目录新增文件影响其内容时说明）。

## Out of Scope

- 镜像推送与版本发布流程（GHCR/Docker Hub、tag 策略、签名）
- 多架构构建（`buildx` 多平台）、K8s/Helm
- TLS 终止、反向代理与可信代理头（`X-Forwarded-For` 仍不信任）
- 多副本、共享限流/吊销存储（Redis 等）
- Windows 容器与 PowerShell
