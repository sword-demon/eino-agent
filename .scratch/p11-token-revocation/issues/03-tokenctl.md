# 03: tokenctl 运维命令

**Spec:** [P11 令牌吊销](../spec.md)

**What to build:** 新的 `cmd/tokenctl` 二进制，提供 `revoke-token`、`revoke-user`、`list`、`prune` 四个子命令，读写服务用的同一个 SQLite。

**Blocked by:** 01

**Status:** resolved

- [x] `cmd/tokenctl/main.go`：显式参数解析（不用 `flag`：它在首个位置参数处停止，会把 `revoke-token <token> --expires …` 的 flag 留在 `Args()` 里），`--flag value` 与 `--flag=value` 均可、flag 在位置参数前后都接受，多余位置参数/未知 flag/flag 缺值都是用法错误；`main` 只做参数分派；用法提示形如 `usage: tokenctl <revoke-token|revoke-user|list|prune> [args]`，未知子命令或缺参以退出码 2 结束。
- [x] 共用装配：`config.LoadStorage()`（与 `Load()` 共用解析流程但跳过运行时校验）→ `store.Open(cfg.SQLite.Path, cfg.SQLite.BusyTimeout)` → `defer Close()`；不启动 HTTP、不需要模型 Key，参数解析先于配置加载。
- [x] `revoke-token <token> [--expires RFC3339]`：`auth.HashToken` 落库，`user_id` 从令牌载荷取（取不到允许为空）；`expires_at` 优先 `--expires`，否则读令牌的 `exp`（不验签，仅用于清理）；两者都没有则报错退出（提示 `--expires`）；解析出的到期时间不晚于当前时间也按用法错误拒绝（否则落库后立刻被 prune 删掉，却报告成功）。写入后执行一次 `prune`。
- [x] `revoke-user <sub> [--at RFC3339]`：默认 `--at` 为当前时间，截断到秒；写入后执行一次 `prune`。
- [x] `list`：打印黑名单（哈希前 12 位 + 用户 + 到期时间）与用户 cutoff 两组记录；空表时输出 `no revocations`。
- [x] `prune`：删除过期黑名单行并打印删除行数。
- [x] 退出码：参数/用法错误 2、运行失败 1、成功 0；错误信息写 stderr 且带 `tokenctl:` 前缀。
- [x] 测试：在 `cmd/tokenctl` 内把子命令逻辑抽成可测函数，用临时 SQLite 覆盖 `revoke-token` 的 `exp` 来源（claim / `--expires` / 都没有）、`revoke-user` 默认时间与 `--at`、`list` 输出、`prune` 行数；`go vet` 无未使用参数。

## Answer

**命令**：`cmd/tokenctl/main.go`，`main` 只做 `run(os.Args[1:], stdout, stderr)` + 退出码分派（`usageError` → 2，其它 → 1，成功 0；错误写 stderr 并带 `tokenctl:` 前缀，用法提示以 `usage: tokenctl <revoke-token|revoke-user|list|prune> [args]` 开头）。

**参数解析**：没用 `flag` 标准库——它在第一个位置参数处停止解析，`revoke-token <token> --expires …` 会让 `NArg()` 变成 1 以外的结果、flag 留在 `Args()` 里，README 与 usage 宣传的写法必然失败。改为 `parseArgs`：识别 `--expires` / `--at`，支持 `--flag value` 与 `--flag=value`，其余视为位置参数，**flag 在位置参数前后都接受**；多余位置参数、未知 flag、flag 缺值都是 `usageError`（exit 2）。解析（`parseAction`）发生在加载配置之前，所以缺参在没有任何 `.env`/模型 Key 的机器上也是 `usage:` + exit 2。

**装配**：`config.LoadStorage()`（与 `Load()` 共用「`.env` → YAML → 默认值 → env 覆盖」，但跳过 `cfg.Validate()`，只校验 `sqlite.path` 非空）→ `store.Open(cfg.SQLite.Path, cfg.SQLite.BusyTimeout)` → `defer Close()`；不启动 HTTP，也不需要 `DEEPSEEK_API_KEY`。

**子命令**：

- `revoke-token <token> [--expires RFC3339]`：`jwt.NewParser(jwt.WithoutClaimsValidation()).ParseUnverified` 读载荷（不验签，`sub`/`exp` 只是元数据），`user_id` 取 `sub`（取不到留空）；`expires_at` 优先 `--expires`，否则取 `exp`，两者都没有时以 `--expires` 提示退出（码 2）。落库用 `auth.HashToken`，输出 `revoked token <哈希前 12 位> (<user>), expires <RFC3339>`，随后 `prune` 一次。
- `revoke-user <sub> [--at RFC3339]`：默认 `--at` 为当前时间，截断到秒；输出 `revoked tokens of "<sub>" issued before <RFC3339>`，随后 `prune`。
- `list`：黑名单（哈希前 12 位 + 用户 + 到期 + 吊销时间）与用户 cutoff 两组；空表输出 `no revocations`。
- `prune`：打印 `pruned N expired token revocation(s)`。

**可测性**：子命令逻辑挂在 `command{store, out, errOut, now}` 上，`now` 可注入，因此测试不需要 config/时钟。

**测试**：`cmd/tokenctl/main_test.go` 用临时 SQLite 覆盖 `revoke-token` 的三种 `exp` 来源（claim / `--expires` / 都没有）、**flag 在前后与 `--flag=value` 三种写法**（`revoke-token` 与 `revoke-user` 各一组）、过去/已过期的到期时间被拒且不落库、参数错误退出码 2 且不落库、`revoke-user` 默认时间（截断到秒）与 `--at`、非法 `--at`、`list` 的空表与两组输出、`prune` 行数、写入后自动 prune、`run` 的未知子命令/多余参数用法提示、「参数错误先于配置加载」（`CONFIG_PATH` 指向不存在的文件 + 无 Key 时仍得到参数错误）、退出码分级。

**验证**：

```
$ go test ./cmd/tokenctl -count=1
ok  	eino-agent/cmd/tokenctl

$ go vet ./cmd/tokenctl
（无输出）

# 真实二进制、临时 DB、无 DEEPSEEK_API_KEY（env -u）
$ tokenctl revoke-token "$TOKEN" --expires 2027-01-09T08:50:53Z
revoked token <hash12> (user-a), expires 2027-01-09T08:50:53Z        # exit 0
$ tokenctl revoke-token --expires 2027-01-09T08:50:53Z "$TOKEN"
revoked token <hash12> (user-a), expires 2027-01-09T08:50:53Z        # exit 0
$ tokenctl revoke-user user-c --at 2026-12-01T00:00:00Z
revoked tokens of "user-c" issued before 2026-12-01T00:00:00Z         # exit 0
$ tokenctl list
revoked tokens: … / user cutoffs: …                                   # exit 0
$ tokenctl revoke-token
tokenctl: revoke-token requires exactly one token                     # exit 2
$ tokenctl revoke-token "$TOKEN" --expires 2020-01-01T00:00:00Z
tokenctl: --expires must be in the future                             # exit 2，未落库
$ tokenctl revoke-token "$TOKEN" --nope x
tokenctl: unknown flag --nope                                         # exit 2
```

**与首版实现的差异**：首版用 `flag` 标准库 + `config.Load()`，审计发现两个实际问题——文档宣传的「位置参数在前 + flag」写法会失败（B1），且 `config.Load()` 的模型校验让吊销强制依赖 `DEEPSEEK_API_KEY`、还会把参数错误掩盖成配置错误（F3）。现改为显式解析 + `config.LoadStorage()`，README 与 ADR-0011 的说法同步更新。

## Comments
