# 06: 文档、E2E 与验收

**Spec:** [P2 可观测性与成本](../spec.md)

**What to build:** 更新 README、`config.yaml`、`.env.example` 与验收脚本，让 P2 的能力可被发现、可复现；扩展 `scripts/e2e.sh` 和覆盖率门槛，完成整体验收。

**Blocked by:** 03, 04, 05

**Status:** ready-for-agent

- [ ] README 增加「可观测性与成本」章节：trace ID / turn ID 约定、价格表与未定价、`/metrics` 抓取示例、成本与 trace 查询示例、已知限制（崩溃丢记录、单进程指标、恢复拆两条 trace）。
- [ ] 把「配额与成本记录」「OTel/Trace」从「P1 不包含」列表移除；「配额（预算上限）」保留为不做。
- [ ] `config.yaml` 增加带注释的 `telemetry` 与 `pricing` 示例；`.env.example` 说明这两块只走 YAML、不受环境变量覆盖。
- [ ] `scripts/e2e.sh` 增加断言：真实回合 `done` 含 usage/cost；`/api/traces` 能查到该请求；`/metrics` 能抓到 `agent_turns_total` 与 `cost_micros_total`。
- [ ] `scripts/coverage.sh` 把 `telemetry` 纳入核心包 80% 门槛。
- [ ] 手工清单补一条：配置价格表后发起一次分析，核对 SQLite `model_calls` 的 token/成本与响应中的数值一致；不配价格表时为 `unpriced`。
- [ ] `go test ./...`、`go test -race ./...`、`go vet ./...`、`./scripts/coverage.sh` 全绿；E2E 在真实 Key 下通过。

## Answer
