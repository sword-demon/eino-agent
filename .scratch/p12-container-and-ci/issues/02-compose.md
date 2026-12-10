# 02: docker-compose 编排与命名规范

**Spec:** [P12 容器化与 CI](../spec.md)

**What to build:** 单服务 `docker-compose.yml`，资源名统一以 `eino-agent` 为前缀；卷、端口、env、健康检查、退出宽限与日志轮转齐全。

**Blocked by:** 01

**Status:** resolved

- [x] 顶层 `name: eino-agent`；服务名 `server`、`container_name: eino-agent-server`。
- [x] `image: ${EINO_AGENT_IMAGE:-eino-agent/server:local}` + `build`（context `.`，`args` 透传 `VERSION`/`COMMIT`/`BUILT_AT`，默认 `dev`/`unknown`/`unknown`）。
- [x] `env_file` 用长语法 `path: .env, required: false`，保证没有 `.env` 时 `docker compose config` 不报错。
- [x] `environment`：`SERVER_ADDR=0.0.0.0:8088`、`SQLITE_PATH=/data/agent.db`、`WORKSPACE_ROOT=/workspace`、`CONFIG_PATH=/app/config.yaml`（不覆盖其它业务配置）。
- [x] `ports: ["127.0.0.1:${EINO_AGENT_PORT:-8088}:8088"]`。
- [x] `volumes`：`eino-agent-data:/data`、`./workspace:/workspace`、`./config.yaml:/app/config.yaml:ro`。
- [x] `volumes` / `networks` 段显式 `name`：`eino-agent-data`、`eino-agent-net`；服务接入该网络。
- [x] `restart: unless-stopped`、`stop_grace_period: 30s`、`security_opt: [no-new-privileges:true]`、`cap_drop: [ALL]`、`logging` json-file `max-size: 10m`/`max-file: "3"`。
- [x] 验证并在 Answer 贴输出：`docker compose config --quiet`；`docker compose up -d` 后 `docker compose ps` 显示 `healthy`、`curl 127.0.0.1:8088/healthz`；`docker compose exec server eino-agent-tokenctl list`；`docker compose down` 后容器与网络移除、命名卷保留；`docker volume inspect eino-agent-data` 确认名称。

## Answer

**新增文件**：`docker-compose.yml`（顶层 `name: eino-agent`，单服务 `server`）。没有改任何 Go 代码。

**服务定义**：`image: ${EINO_AGENT_IMAGE:-eino-agent/server:local}` + `build`（`context: .`，`args` 写死 `VERSION: dev` / `COMMIT: unknown` / `BUILT_AT: unknown`——Compose 插值变量只允许 `EINO_AGENT_IMAGE` 与 `EINO_AGENT_PORT`，所以构建参数不用变量，需要覆盖时 `docker compose build --build-arg`）；`container_name: eino-agent-server`；`restart: unless-stopped`；`stop_grace_period: 30s`；`security_opt: [no-new-privileges:true]`；`cap_drop: [ALL]`；`logging` json-file `max-size: 10m` / `max-file: "3"`。

**env 与端口**：`env_file: [{path: .env, required: false}]`（没有 `.env` 时 `docker compose config` 不报错）；`environment` 只覆盖 `SERVER_ADDR=0.0.0.0:8088`、`SQLITE_PATH=/data/agent.db`、`WORKSPACE_ROOT=/workspace`、`CONFIG_PATH=/app/config.yaml`；`ports: ["127.0.0.1:${EINO_AGENT_PORT:-8088}:8088"]`。

**卷与网络**：`eino-agent-data:/data`、`./workspace:/workspace`、`./config.yaml:/app/config.yaml:ro`；`volumes.eino-agent-data.name: eino-agent-data`、`networks.eino-agent-net.name: eino-agent-net`。

**验证（真实输出）**：

```
$ docker compose config --quiet        # 无输出，退出码 0

$ docker compose up -d
 Network eino-agent-net Created
 Container eino-agent-server Created
 Container eino-agent-server Started

$ docker compose ps
NAME                IMAGE                     SERVICE   STATUS                  PORTS
eino-agent-server   eino-agent/server:local   server    Up 8 seconds (healthy)  127.0.0.1:8088->8088/tcp

$ curl -s 127.0.0.1:8088/healthz
{"status":"ok"}
$ curl -s 127.0.0.1:8088/api/version
{"code":0,"message":"ok","data":{"version":"p12-local","commit":"aa6ac65",…},"trace_id":"…"}

$ docker compose exec -T server eino-agent-tokenctl list
no revocations

$ docker volume inspect eino-agent-data --format '{{.Name}} driver={{.Driver}} mountpoint={{.Mountpoint}}'
eino-agent-data driver=local mountpoint=/var/lib/docker/volumes/eino-agent-data/_data
$ docker network inspect eino-agent-net --format '{{.Name}} driver={{.Driver}}'
eino-agent-net driver=bridge

$ docker compose down
 Container eino-agent-server Removed
 Network eino-agent-net Removed
# 卷仍在：docker volume ls --filter name=eino-agent-data → eino-agent-data
```

`docker compose up -d --build` 也验证过：从 compose 自己的 `build` 段重建镜像成功，容器 healthy，镜像 label `version=dev`（构建参数默认值）。挂载语义也实测：`/workspace` 可写（`touch` 成功）、`/app/config.yaml` 只读（`Read-only file system`）。

验证后 `docker compose down --rmi local -v`，容器/网络/卷/本地镜像标签均无残留。
## Comments
