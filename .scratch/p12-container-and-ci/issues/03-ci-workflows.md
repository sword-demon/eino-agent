# 03: GitHub Actions 工作流

**Spec:** [P12 容器化与 CI](../spec.md)

**What to build:** `.github/workflows/ci.yml`（默认门槛）与 `.github/workflows/e2e.yml`（手动、需 secret 的真实模型验收）。

**Blocked by:** 01, 02

**Status:** resolved

- [x] `ci.yml`：`name: CI`；触发 `push`（`branches: [main]`）、`pull_request`、`workflow_dispatch`；`permissions: contents: read`；`concurrency` 按分支取消旧运行。
- [x] job `test`：`actions/checkout`、`actions/setup-go`（`go-version-file: go.mod`、`cache: true`），依次 `go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1`、`./scripts/coverage.sh`。
- [x] 三个 job 都设了 `timeout-minutes`（`test` 20、`image` 20、`compose` 10）：`-race` 全量偏慢，但没有卡死 job 占满默认 6 小时的余地。
- [x] job `image`：`docker build --build-arg VERSION=ci -t eino-agent/server:ci .`；`docker run -d --name eino-agent-server-ci -e DEEPSEEK_API_KEY=ci-placeholder -p 18088:8088 eino-agent/server:ci`；用 shell 循环等 `/healthz`（带超时与失败日志）；`docker exec eino-agent-server-ci eino-agent-tokenctl list`；`docker rm -f` 清理（`if: always()`）。
- [x] job `compose`：`docker compose config --quiet`（GitHub runner 自带 compose v2；若 runner 无 compose 则 `docker compose version` 失败要让该 job 明确报错，不要静默跳过）。
- [x] `e2e.yml`：`name: E2E`；只 `workflow_dispatch`；`timeout-minutes: 30`；步骤用 `env: DEEPSEEK_API_KEY: ${{ secrets.DEEPSEEK_API_KEY }}` + 先判空（空则 `exit 1` 并给出提示），然后 `./scripts/e2e.sh`；`curl`/`python3` 用 runner 自带（必要时显式检查）。
- [x] 动作版本固定到主版本（`checkout@v4`、`setup-go@v5`），不引入第三方 action。
- [x] 用 `actionlint` 校验两个文件（`docker run --rm -v "$PWD":/repo -w /repo rhysd/actionlint:latest` 或 `go run github.com/rhysd/actionlint/cmd/actionlint@latest`），把输出贴进 Answer；`yamllint`/`python3 -c "import yaml"` 至少确认可解析。
- [x] 不新增 `Makefile`/`Taskfile`；workflow 里不缓存镜像、不推送镜像。

## Answer

**新增文件**：`.github/workflows/ci.yml`、`.github/workflows/e2e.yml`。没有改任何 Go 代码，也没有新增 `Makefile`/`Taskfile`。

**`ci.yml`**：`name: CI`；`on: push(branches: [main]) / pull_request / workflow_dispatch`；`permissions: contents: read`；`concurrency: ci-${github.ref}` + `cancel-in-progress: true`。三个 job：

- `test`：`actions/checkout@v4` + `actions/setup-go@v5`（`go-version-file: go.mod`、`cache: true`），依次 `go build ./...`、`go vet ./...`、`go test ./... -count=1`、`go test -race ./... -count=1`、`./scripts/coverage.sh`。
- `image`：`docker build --build-arg VERSION=ci --build-arg COMMIT=${GITHUB_SHA::7} -t eino-agent/server:ci .`，`docker run -d --name eino-agent-server-ci -e DEEPSEEK_API_KEY=ci-placeholder -p 18088:8088 …`，用 30 次 × 1s 的循环等 `/healthz`（超时打印 `docker logs` 后 `exit 1`），`docker exec … eino-agent-tokenctl list`，`if: always()` 里 `docker rm -f`。
- `compose`：`docker compose version` + `docker compose config --quiet`（runner 没有 compose 插件时第一步就会失败，不会静默跳过）。

**超时**：`test` 与 `image` 各 `timeout-minutes: 20`、`compose` 10——`-race` 全量偏慢，但 20 分钟足够，也不至于让卡死的 job 占满默认 6 小时。

**`e2e.yml`**：`name: E2E`，只 `workflow_dispatch`，`timeout-minutes: 30`，`permissions: contents: read`；先以 `env: DEEPSEEK_API_KEY: ${{ secrets.DEEPSEEK_API_KEY }}` 判空（空则 `::error::` + `exit 1`），再 `command -v curl` / `python3`，最后带同一个 secret 跑 `./scripts/e2e.sh`。

**验证（真实输出）**：

```
$ docker run --rm -v "$PWD":/repo -w /repo rhysd/actionlint:latest .github/workflows/ci.yml .github/workflows/e2e.yml
# 无输出，退出码 0

$ docker run --rm -v "$PWD":/repo -w /repo rhysd/actionlint:latest -version
1.7.12
installed by building from source
built with go1.26.1 compiler for linux/arm64
```

**局限（如实说明）**：GitHub Actions 无法在本机真实执行，所以 workflow 的「跑起来」只做了静态校验（actionlint 1.7.12，同时覆盖 YAML 解析与 schema）与本地等价命令（`docker build`、`docker run` 起容器打 `/healthz` 与 `eino-agent-tokenctl list`、`docker compose config --quiet`、`go build/vet/test/coverage`）。本机没有 PyYAML，`python3 -c "import yaml"` 不可用，YAML 可解析性由 actionlint 与 `docker compose config` 覆盖。
## Comments
