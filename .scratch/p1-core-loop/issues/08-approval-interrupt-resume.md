# 08: 审批、中断与恢复

**Spec:** [P1 核心闭环](../spec.md)

**What to build:** 破坏性终端命令不再直接拒绝，而是挂起运行、写入 pending 审批和检查点，并通过 SSE `interrupt` 通知客户端；客户端调用 `/api/chat/resume` 批准或拒绝；批准后从检查点恢复并执行命令，拒绝则返回拒绝结果并继续对话；审批状态和检查点正确持久化与清理；重复恢复和缺失检查点有明确业务错误。

**Blocked by:** 07（终端安全执行）

**Status:** ready-for-agent

- [ ] 破坏性命令触发 SSE `interrupt`，字段含 `approval_id`、`checkpoint_id`、`interrupt_id`、`tool_name`、`arguments`、`reason`；审批记录为 pending，检查点存在。
- [ ] `POST /api/chat/resume` 批准后命令执行并产生文件系统副作用；审批最终为 executed（执行失败为 failed）；收到 `done`；检查点删除。
- [ ] 拒绝后命令未执行，工具结果为「用户拒绝执行」并附 comment；审批为 rejected；会话正常 `done`；检查点删除。
- [ ] 对同一审批重复 resume 返回 400 业务错误，命令不重复执行。
- [ ] 审批不存在、不属于该会话、或检查点缺失时返回明确的 400/403 业务错误，不 panic。
- [ ] 同一会话同时只允许一个待审批中断；出现多个根因中断时返回明确错误。
- [ ] 审批记录持久化会话、工具、参数、状态、用户说明和时间，参数与结果写入前脱敏、截断，可供审计。
- [ ] 集成测试覆盖批准、拒绝、幂等、缺失检查点、越权审批；`go test ./...` 通过。
