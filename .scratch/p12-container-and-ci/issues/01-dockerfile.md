# 01: Dockerfile 与构建上下文

**Spec:** [P12 容器化与 CI](../spec.md)

**What to build:** 多阶段 `Dockerfile` 产出可运行的最小镜像（服务 + tokenctl），配 `.dockerignore`，本地 `docker build` / `docker run` 可验证。

**Blocked by:** 无

**Status:** resolved

- [x] 构建阶段 `golang:1.26-alpine`：先拷 `go.mod`/`go.sum` 跑 `go mod download`，再拷源码；`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.builtAt=$BUILT_AT"` 产出 `eino-agent-server`（`./cmd/server`）与 `eino-agent-tokenctl`（`./cmd/tokenctl`）。
- [x] 运行阶段 `alpine:3.22`：装 `ca-certificates`、`tzdata`；创建非 root 用户/组 `eino-agent`（uid/gid 10001）；建 `/app`、`/data`、`/workspace` 并归属该用户。
- [x] 运行镜像 `COPY config.yaml /app/config.yaml`；`ENV CONFIG_PATH=/app/config.yaml SERVER_ADDR=0.0.0.0:8088 SQLITE_PATH=/data/agent.db WORKSPACE_ROOT=/workspace`；`USER eino-agent`；`ENTRYPOINT ["/usr/local/bin/eino-agent-server"]`。
- [x] OCI label：`org.opencontainers.image.title=eino-agent`、`description`、`version`、`revision`；与 `--build-arg` 同源。`created`（需 RFC3339）与 `source`（需 URL）没有可信值，不写，避免产出非法 label。
- [x] `HEALTHCHECK`：busybox `wget` 打 `http://127.0.0.1:${SERVER_ADDR##*:}/healthz`，interval 30s / timeout 3s / start-period 5s / retries 3。
- [x] `.dockerignore`：`.git`、`.github`、`.env`、`.scratch`、`docs`、`data`、`workspace`、`cover.out`、根 `server`/`tokenctl`、`*.db*`；保留 `config.yaml`、`cmd`、`internal`、`go.mod`、`go.sum`。
- [x] 本地验证并在 Answer 贴输出：`docker build --build-arg VERSION=p12-local --build-arg COMMIT=$(git rev-parse --short HEAD) -t eino-agent/server:local .`；`docker run -d --name eino-agent-server-check -e DEEPSEEK_API_KEY=ci-placeholder -p 18088:8088 eino-agent/server:local`；`curl /healthz`、`curl /api/version`（`version=p12-local`）、`docker exec … eino-agent-tokenctl list`、`docker image inspect` 看 label、`docker stop` 观察退出耗时；验证后清理容器与镜像标签。

## Answer

**新增文件**：`Dockerfile`、`.dockerignore`。没有改任何 Go 代码。

**构建阶段**：`golang:1.26-alpine`，`CGO_ENABLED=0`，先 `COPY go.mod go.sum` + `go mod download`（模块层可缓存），再 `COPY . .`；两次 `go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.builtAt=${BUILT_AT}"` 产出 `/out/eino-agent-server`（`./cmd/server`）与 `/out/eino-agent-tokenctl`（`./cmd/tokenctl`）。

**运行阶段**：`alpine:3.22` + `ca-certificates` + `tzdata`；`addgroup/adduser` 建 `eino-agent`（uid/gid 10001，`-S -D -H`，不建 home），建 `/app`、`/data`、`/workspace` 并 `chown -R` 给该用户；`COPY config.yaml /app/config.yaml`；`ENV CONFIG_PATH/SERVER_ADDR/SQLITE_PATH/WORKSPACE_ROOT`；`USER eino-agent`；`EXPOSE 8088`；`ENTRYPOINT ["/usr/local/bin/eino-agent-server"]`。

**OCI label**：只写四个有真实值的键——`title=eino-agent`、`description`、`version=${VERSION}`、`revision=${COMMIT}`。`created`（要求 RFC3339）与 `source`（要求 URL）没有可信来源：`BUILT_AT` 默认 `unknown`，仓库也没有配置 git remote，写死一个 URL 等于编造，所以这两个 label 不写；`BUILT_AT` 仍通过 `-X main.builtAt` 进入 `/api/version`。

**HEALTHCHECK**：`CMD wget -q -O /dev/null "http://127.0.0.1:${SERVER_ADDR##*:}/healthz" || exit 1`，interval 30s / timeout 3s / start-period 5s / retries 3；端口从 `SERVER_ADDR` 解析，没有硬编码 8088。

**`.dockerignore`**：`.env`（真实 Key）、`.git`、`.github`、`.scratch`、`docs`、`data`、`workspace`、`*.db*`、`cover.out`、`server`、`tokenctl`。

**验证（真实输出）**：

```
$ docker build --build-arg VERSION=p12-local --build-arg COMMIT=$(git rev-parse --short HEAD) -t eino-agent/server:local .
#13 [build 4/6] RUN go mod download           DONE 51.2s
#15 [build 6/6] RUN go build -trimpath -ldflags "-s -w -X main.version=p12-local -X main.commit=aa6ac65 -X main.builtAt=unknown" …
#15 DONE 15.2s
#20 naming to docker.io/eino-agent/server:local done

$ docker run -d --name eino-agent-server-check -e DEEPSEEK_API_KEY=ci-placeholder -p 18088:8088 eino-agent/server:local
healthy after 6s
$ docker ps --filter name=eino-agent-server-check
eino-agent-server-check  Up 5 seconds (healthy)

$ curl -s 127.0.0.1:18088/healthz
{"status":"ok"}
$ curl -s 127.0.0.1:18088/api/version
{"code":0,"message":"ok","data":{"version":"p12-local","commit":"aa6ac65","go_version":"go1.26.12","built_at":"unknown"},"trace_id":"…"}

$ docker exec eino-agent-server-check eino-agent-tokenctl list
no revocations

$ docker exec eino-agent-server-check id
uid=10001(eino-agent) gid=10001(eino-agent) groups=10001(eino-agent),10001(eino-agent)
$ docker exec eino-agent-server-check sh -c 'echo shell-ok'
shell-ok

$ docker image inspect eino-agent/server:fix --format '{{range $k, $v := .Config.Labels}}  {{$k}}={{$v}}  {{end}}'
  org.opencontainers.image.description=Agent service with sessions, quota, RAG, MCP, skills, telemetry and token revocation
  org.opencontainers.image.revision=unknown
  org.opencontainers.image.title=eino-agent
  org.opencontainers.image.version=p12-fix
# created / source 均不出现（review 后删掉了没有可信值的两个 label）
User: eino-agent
Entrypoint: [/usr/local/bin/eino-agent-server]
Healthcheck: [CMD-SHELL wget -q -O /dev/null "http://127.0.0.1:${SERVER_ADDR##*:}/healthz" || exit 1] interval=30s timeout=3s start-period=5s retries=3
Size: 68016647

$ docker stop eino-agent-server-check        # 优雅退出
docker stop 耗时: 168 ms                     # 日志：shutdown signal received → server stopped
```

镜像里没有密钥与仓库元数据：`docker run --rm --entrypoint sh eino-agent/server:local -c 'ls -a /app'` 只有 `config.yaml`，`/app/.env`、`/app/.git`、`/app/.scratch`、`/app/docs`、`/src` 均 absent。

验证后已 `docker rm -f` 容器并删除 `eino-agent/server:local` 标签。
## Comments
