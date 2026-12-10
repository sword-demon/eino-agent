# 05: 既有缺陷——相对 sqlite.path 让服务启动失败

**Spec:** [P13 React 前端](../spec.md)

**What to build:** 修 `internal/report.openReadOnly` 的 URI 构造：相对路径被序列化成 `file://./data/agent.db?...`，`//` 之后被当作 authority，导致 `go run ./cmd/server`（默认 `sqlite.path: ./data/agent.db`）启动即失败。这个缺陷与 P13 的代码无关（HEAD 上同样复现），但它让 README 的快速开始与前端小节的启动命令必然失败，属本阶段验收路径的阻塞项。

**Blocked by:** 无

**Status:** resolved

- [x] `openReadOnly` 先用 `filepath.Abs` 把路径绝对化，再构造 `url.URL{Scheme:"file", Path: abs, RawQuery: "mode=ro&_pragma=query_only(1)"}`；不要用 `url.PathEscape`（会把分隔符转义，且解决不了 authority 问题）。
- [x] 单元测试：在临时目录里创建库，用**相对路径**（`os.Chdir` 到临时目录后传 `"./agent.db"`）打开可读连接并读到 schema（`Schema()` 内部查 `sqlite_master`；`Query("…sqlite_master…")` 会被报表工具自身的「禁止系统表」闸门拒绝，不能用作断言）；保留既有的绝对路径与非法文件用例。
- [x] 手工验证：仓库根执行 `go run ./cmd/server`（默认配置，`.env` 有 Key）能起并打 `/healthz`，随后正常退出；`SQLITE_PATH=$PWD/data/agent.db` 行为不变。
- [x] README 不需要为这个缺陷加「必须绝对路径」的临时说明（若已加，删掉）。

## Answer

**根因确认**：`internal/report.openReadOnly` 把调用方给的路径原样塞进 `url.URL{Scheme: "file", Path: path}`。相对路径会被序列化成 `file://./data/agent.db?mode=ro&…`——`//` 之后被当成 authority，驱动返回的是一个误导性的 `SQL logic error: out of memory (1)`。已在 `git worktree` 的 HEAD（aa6ac65）上复现，与 P13 无关。

**改动**：`internal/report/report.go` 的 `openReadOnly` 先 `filepath.Abs(path)` 再构造 URL（失败时保留原路径），没有用 `url.PathEscape`（它只会转义分隔符，authority 问题依旧）；新增 `net/url`/`path/filepath` 之外的依赖为零。`report.Open` 的其余逻辑（只读 DSN、`query_only`、单连接、schema 探活）不变。

**测试**：`internal/report/report_test.go` 新增 `TestOpenAcceptsRelativePath`——在临时目录建库（`store.Open` 跑完迁移后关闭），`os.Chdir` 进该目录，用 `"./agent.db"` 打开并断言 `Schema()` 能列出表（`Schema` 内部读 `sqlite_master`；`Query` 不能用作断言，因为报表工具自己禁止查询系统表）。`t.Cleanup` 恢复原工作目录，既有的绝对路径与非法文件用例保持通过。

**手工验证**：

```
$ go build ./... && go vet ./...
build/vet ok

$ go run ./cmd/server            # 仓库根、默认配置（sqlite.path: ./data/agent.db）
{"level":"INFO","msg":"server listening","addr":"127.0.0.1:8088",…}
{"level":"INFO","msg":"pruned telemetry",…}
$ curl -s 127.0.0.1:8088/healthz
{"status":"ok"}
^C → {"level":"INFO","msg":"shutdown signal received"} / {"msg":"server stopped"}

$ SQLITE_PATH="$PWD/data/agent.db" go run ./cmd/server      # 绝对路径行为不变
同上：listening → /healthz {"status":"ok"} → 正常退出
```

README 没有加过「必须绝对路径」的说明，因此无需删除。

## Comments
