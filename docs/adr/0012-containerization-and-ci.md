# 容器化与 CI 以单一 `eino-agent` 前缀和两个 workflow 落地

P12 收掉 P1 清单里的最后一项工程化缺口：此前只有 `go run ./cmd/server` 一条路，工具链、`/bin/sh`、证书、时区都要手工准备，`go test`/`vet`/覆盖率全靠人记得跑。裁决为**一套以 `eino-agent` 为前缀的容器资源 + 一个默认 CI workflow + 一个手动 E2E workflow**，不引入编排平台（D1、D7）。

## Considered Options

- **统一资源前缀 `eino-agent` vs 各自命名**：module 名、telemetry `service_name`、仓库目录名已经是 `eino-agent`；把镜像、容器、网络、卷都挂上同一前缀，规则只有一张表，也不会与 `agent`/`server` 这类通用词漂移。配置键与 `SERVER_`/`AUTH_` 等 env 前缀是「域前缀」，保持不动（D1）。
- **alpine vs scratch/distroless**：`terminal_exec` 真的执行 `sh -c`，`bwrap` 探测也依赖常规目录布局；alpine 同时提供 `/bin/sh`、busybox `wget`（健康检查不必额外装 curl）与时区数据。`CGO_ENABLED=0` + `-trimpath` + `-s -w` 已足够小（D2）。
- **`-ldflags -X` 注入版本 vs 运行时读环境变量**：`cmd/server` 本来就有可覆盖的 `version`/`commit`/`builtAt` 包级变量；构建期注入让 `/api/version` 与 OCI label 同源，不需要额外配置面（D3）。
- **`config.yaml` 进镜像 vs 只挂载**：进镜像保证 `docker run` 开箱可用，Compose 再把宿主文件只读挂到同一路径，改配置不必重建镜像；`.env` 则相反——它是真实密钥，必须留在镜像外，只经 `env_file` 注入（D4）。
- **命名卷 `/data` + 宿主 `./workspace` vs 全部命名卷**：SQLite（含 WAL）属于容器数据，放进命名卷最干净；`workspace` 里的 `skills/` 与用户项目属于宿主，必须 bind mount 且可写，否则配置校验会启动失败（D5）。
- **`stop_grace_period: 30s` vs 用默认 10s**：`shutdown_timeout` 默认 10s、SSE `write_timeout` 90s，默认宽限正好卡在边界上，长连接会被硬切（D6）。
- **CI 分两层 vs 全放进一条流水线**：真实模型 e2e 要密钥、要网络、要几分钟且花钱，放进默认流水线会让每次推送都变贵变脆；拆成 `ci.yml`（build/vet/test/race/coverage + 镜像冒烟 + compose 校验）与手动 `e2e.yml`，各自职责单一（D7）。

## Consequences

- **镜像只含运行必需品**：两个静态二进制、`config.yaml`、alpine 基础层；`.env`、`.git`、`.scratch`、`docs`、`data`、`workspace` 全部由 `.dockerignore` 排掉。
- **非 root 运行**：uid/gid 10001，`/app`、`/data`、`/workspace` 在镜像内归属该用户，命名卷首次挂载继承属主；Linux 宿主上的 `./workspace` 需自行 `chown` 到 10001，否则工具写不进去。
- **配置面不变**：容器只覆盖 `SERVER_ADDR`/`SQLITE_PATH`/`WORKSPACE_ROOT`/`CONFIG_PATH` 四项，其余仍由 `config.yaml` 与既有 env 决定。
- **CI 不推送镜像**：构建只为冒烟（起容器打 `/healthz` 与 `eino-agent-tokenctl list`），tag 只在本地存在；多架构、GHCR、K8s、TLS 终止与多副本都不在本阶段。
- **`actionlint` 是 workflow 的唯一静态校验**：GitHub Actions 无法在本机真跑，CI 首次真实执行前只能靠 `actionlint` 与本地等价命令（`docker build`、`docker compose config`、`go test`）兜底。
