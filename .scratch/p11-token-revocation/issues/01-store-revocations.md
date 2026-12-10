# 01: 吊销表与存储方法

**Spec:** [P11 令牌吊销](../spec.md)

**What to build:** 在业务库里加 `revoked_tokens` 与 `user_revocations` 两张表，并提供「吊销单个令牌」「按用户吊销旧令牌」「判定是否吊销」「清理过期黑名单行」四个方法。

**Blocked by:** 无

**Status:** resolved

- [x] `internal/store` 新增 `RevokedToken{TokenHash string /*PK, size:64*/; UserID string /*index*/; ExpiresAt, RevokedAt time.Time}`，`TableName()` 用默认或显式命名均可，风格对齐 `ModelCall`/`Span`。
- [x] 新增 `UserRevocation{UserID string /*PK*/; RevokedBefore, RevokedAt time.Time}`。
- [x] 两张表加入 `store.Open` 的 `AutoMigrate` 列表；`user_id` 加索引；时间字段一律 `time.Time`（UTC 写入）。
- [x] `RevokeToken(ctx, tokenHash, userID string, expiresAt, now time.Time) error`：`OnConflict` upsert，重复吊销幂等，`expires_at` 取较大值以免重复吊销缩短记录寿命。
- [x] `RevokeUserBefore(ctx, userID string, revokedBefore, now time.Time) error`：截断到秒并 upsert；多次吊销取**较大**的 `revoked_before`（后一次不会把前一次作废）。
- [x] `Revoked(ctx, tokenHash, userID string, issuedAt time.Time) (bool, error)`：先查黑名单命中即 true；再查该用户 cutoff，`cutoff` 非零且（`issuedAt.IsZero()` 或 `issuedAt.Before(cutoff)`）即 true。
- [x] `PruneRevocations(ctx, now time.Time) (int64, error)`：删除 `expires_at < now` 的黑名单行，返回删除行数；`now` 为零值时报错。
- [x] `ListRevocations(ctx) ([]RevokedToken, []UserRevocation, error)`：按 `revoked_at` 倒序，供 CLI `list` 使用（黑名单行多时可截断到最近 100 行，注释写明）。
- [x] 单元测试（`openTestStore` 起步）：命中/未命中、upsert 幂等、cutoff 边界（`iat` 早于/等于/晚于 cutoff）、无 `iat` 视为吊销、cutoff 取大值、`prune` 只删过期行。

## Answer

**表**：`internal/store/revocation.go` 新增 `RevokedToken{TokenHash(PK, size:64); UserID(index idx_revoked_tokens_user); ExpiresAt(index idx_revoked_tokens_expires); RevokedAt}` 与 `UserRevocation{UserID(PK); RevokedBefore; RevokedAt}`，时间一律 `time.Time`、写入前 `.UTC()`。两张表加进 `store.Open` 的 `AutoMigrate` 列表（`store.go:159`）。

**方法**：

- `RevokeToken`：`clause.OnConflict` upsert，重复吊销幂等——`expires_at` 取 `MAX(旧, 新)`（重复吊销不会缩短记录寿命），`revoked_at` 保留首次写入时间，`user_id` 用 `COALESCE(NULLIF(excluded.user_id,''), 旧值)` 避免空值覆盖已知归属。缺 `token_hash` / `expires_at` / `now` 直接报错（零值 `expires_at` 会被下一次 prune 立刻删掉，等于吊销失效）。
- `RevokeUserBefore`：cutoff 先 `.UTC().Truncate(time.Second)`，upsert 时 `revoked_before` 取 `MAX`，后一次的更早时间不会把前一次作废。
- `Revoked`：先按 `token_hash` 计数（黑名单命中即 true，与 `user_id` 无关），再查 `user_revocations`；`cutoff` 非零且（`issuedAt.IsZero()` 或 `issuedAt.Before(cutoff)`）即 true——严格小于，同一秒签发的令牌不受影响。
- `PruneRevocations`：删 `expires_at < now`，返回行数；`now` 零值报错。用户 cutoff 不清理。
- `ListRevocations`：两张表各按 `revoked_at DESC`，黑名单截断到最近 100 行（注释写明原因），供 CLI `list`。

**测试**：`internal/store/revocation_test.go` 覆盖命中/未命中、跨用户不影响、upsert 幂等（单行 + 较大 `expires_at` + 首次 `revoked_at` + 不丢 `user_id`）、参数校验、cutoff 边界（早于/等于/晚于、无 `iat`、另一个用户不受影响）、cutoff 截断与取大值、`prune` 只删过期行且不动 cutoff、空表列表。

**验证**：

```
$ go test ./internal/store -run "Revok|Prune|List" -count=1
ok  	eino-agent/internal/store
```

## Comments
