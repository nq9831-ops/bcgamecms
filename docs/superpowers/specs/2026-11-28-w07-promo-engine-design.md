# W07 营销活动与优惠引擎设计

- 日期：2026-11-28
- 窗口：W07
- 分支：`feat/w07-promo`
- Worktree：`/Users/hc/Documents/bcgame-w07`
- 状态：设计已获用户批准

## 1. 目标与边界

建立可配置、可审计、可重试的优惠引擎核心，覆盖：

1. 首充与充值送活动判定。
2. 优惠券原子核销。
3. 赠金发放至账本 `bonus_locked` 桶。
4. 有效投注流水累计与达标释放。
5. 本地凭证、账本幂等分录和条件状态更新组成的 Saga。

本窗口只新增 `internal/promo/`、`db/promo/` 和本窗口报告，不修改 `internal/ledger/`、`internal/deposit/`、`internal/game/`，不增加依赖，不实现后台 UI、活动审批、预算/库存、风控、过期回收或资金域接线。

## 2. 已确认的约束

- 金额使用整数最小单位，时间为 UTC。
- 用户赠金桶为 `bucket=4`，可用桶为 `bucket=1`。
- 所有资金变动通过 `internal/ledger.Store`，不直接更新账本余额。
- 促销库与账本分 schema，跨 schema 不建外键。
- 测试使用 `promo`、`public_promo`、`promo_ledger_down`，真实连接 PostgreSQL，不允许 skip。
- `PLATFORM_PROMO_EXPENSE` 已存在于 28 号文档，但当前冻结的 `db/ledger/migrations/001_init.sql` 未注册。测试账本副本显式补种该科目；生产修复作为审计期申请，不在 W07 修改账本迁移。

## 3. 方案选择

采用“本地凭证先行 + 账本幂等分录 + 条件更新”的 Saga。

- 本地事务提交事件、待发放 grant 或待释放流水状态。
- 账本使用稳定 `journal_no`，以 `JournalExists` 判断已提交真值。
- 账本失败时回滚本地状态更新，保留可重试凭证。
- `Post` 返回错误但分录实际已提交时，通过 `JournalExists` 恢复，不重复入账。

不采用促销与账本同库事务，因为部署边界不允许；不直接查询充值表判首充，因为会引入跨域写依赖且无法保证事件顺序。

## 4. 对外接口

新增 `promo.Store`，由 `NewStore(*pgxpool.Pool)` 构造：

```go
EvaluateDeposit(ctx, lg, tenantID, userID, currency, amountMinor, depositOrderID) ([]Grant, error)
RedeemCoupon(ctx, lg, tenantID, userID, code) (Grant, error)
AccrueTurnover(ctx, lg, tenantID, userID, stakeMinor) ([]Grant, error)
Release(ctx, lg, tenantID, userID, grantID) error
```

- `EvaluateDeposit` 返回本次已发放或本次恢复发放的 grant；未命中返回空切片。
- `RedeemCoupon` 返回核销对应的 grant；成功后重复核销返回 `ErrCouponAlreadyRedeemed`。
- `AccrueTurnover` 返回本次完成释放的 grant；`stakeMinor=0` 用于恢复一次已达标的释放，负数拒绝。
- `Release` 可单独重试，未达标返回 `ErrWageringIncomplete`。
- `AccrueTurnover` 的 `lg` 参数经用户确认新增，以保证达标后自动完成账本释放。

## 5. 数据模型

迁移 `db/promo/migrations/001_init.sql` 使用 `BEGIN; ... COMMIT;`，表名不硬编码 schema。

### 5.1 `promo_campaigns`

关键字段：

- `id`、`tenant_id`、`code`、`type`（1 首充、2 充值送、3 优惠券）。
- `status`（沿用 15/29 号：1 草稿、2 待审、3 进行中、4 暂停、5 结束、6 拒绝）。
- `rules jsonb`、`rules_version`。
- `start_at`、`end_at`、`per_user_limit`。
- `created_at`、`updated_at`。

约束：租户内 code 唯一，`end_at > start_at`，`per_user_limit > 0`，仅 `status=3` 且在当前时间窗内可命中。

### 5.2 `promo_deposit_events`

每笔成功充值只登记一次，用于跨活动判定首充：

- `id`、`tenant_id`、`deposit_order_id`、`user_id`、`currency`、`amount_minor`、`created_at`。
- `UNIQUE(tenant_id, deposit_order_id)`。
- 同键不同用户、币种或金额视为冲突，拒绝静默覆盖。
- 首充口径：按用户串行登记后，该事件是用户在促销域的首条成功充值事件。低于活动门槛的首次充值仍占首充事件位。

### 5.3 `promo_coupons`

- `id`、`tenant_id`、`campaign_id`、`code`、`user_id`（可空）、`status`。
- `issued_at`、`expire_at`、`redeemed_at`。
- 状态：1 未使用、2 已使用、3 已过期。
- code 全局唯一；未指定用户的券由首次有效核销者占用。

### 5.4 `promo_grants`

- `id`、`tenant_id`、`user_id`、`campaign_id`、`coupon_id`（可空）。
- `reward_minor`、`currency`、`status`（1 待发放、2 已发放、3 已扣回）。
- `idempotency_key`、`journal_no`、`expire_at`、`issued_at`、`created_at`、`updated_at`。
- `UNIQUE(tenant_id, idempotency_key)`，`UNIQUE(coupon_id)`。
- 充值幂等键：`promo:<depositOrderID>:<campaignID>`。
- 券幂等键：`promo:coupon:<couponID>:<campaignID>`。
- 发放分录号：`promo-grant:<grantID>`。

### 5.5 `promo_wagering`

- `grant_id` 主键并引用同 schema grant。
- `required_minor`、`accrued_minor`、`status`（1 进行中、2 已完成）。
- `release_journal_no`、`released_at`、`created_at`、`updated_at`。
- `0 <= accrued_minor <= required_minor`。
- 释放分录号：`promo-release:<grantID>`。

同 schema 关联使用外键；用户、账本、注单只保存业务 ID，不建跨 schema 外键。

## 6. 活动规则

`rules` 保存不可变快照，核心结构如下：

```json
{
  "trigger": {
    "min_amount_minor": 10000,
    "max_amount_minor": 5000000
  },
  "reward": {
    "calc": "percent",
    "percent_bp": 2000,
    "fixed_minor": 0,
    "max_reward_minor": 200000
  },
  "constraint": {
    "turnover_multiple": 15,
    "expire_seconds": 604800
  }
}
```

- `calc=fixed` 使用正数 `fixed_minor`。
- `calc=percent` 使用 `1..10000` 的 `percent_bp`，按 29 号统一口径向下取整。
- 百分比乘法与打码乘法均做 `int64` 溢出检查。
- 奖励应用 `max_reward_minor` 上限；最终奖励必须大于零。
- `required_minor = reward_minor × turnover_multiple`。
- 首充活动要求当前事件为首笔；充值送按每笔符合条件的充值触发，受每用户次数上限约束。
- 优惠券没有充值金额基数，只接受固定奖励规则。
- 规则在创建 grant 时解析并快照到 grant/wagering，后续活动规则修改不影响已发奖励。

## 7. 核心流程

### 7.1 充值判定与发放

1. 校验租户、用户、币种和正数金额。
2. 按用户获取事务咨询锁，串行化同一用户的充值事件登记。
3. 幂等写入 `promo_deposit_events`，冲突 payload 拒绝。
4. 查询当前有效且类型为 1/2 的活动，按稳定顺序逐条判定金额与首充条件。
5. 按活动获取用户级锁，统计该用户既有 grant；达到 `per_user_limit` 时跳过。
6. 事务内创建 `status=1` grant、`status=1` wagering 和对应幂等键。
7. 本地事务提交后调用发放 Saga。
8. 若多个活动部分成功，返回已发放结果与错误；同一充值重试跳过已发放 grant，继续待发放 grant。

### 7.2 赠金发放 Saga

1. 锁定待发放 grant，防止并发重复推进。
2. 检查 `promo-grant:<grantID>` 是否已存在。
3. 不存在时创建用户主钱包与 `PLATFORM_PROMO_EXPENSE` 平台账户。
4. 调用 `ledger.Post`：平台费用科目 `D`，用户钱包 `bonus_locked(4)` `C`。
5. `Post` 报错后再次检查分录；已提交则继续，未提交则保留 grant 待发放状态并返回错误。
6. 条件更新 grant `1→2`，写 `issued_at`。
7. 若打码要求为零，发放后立即进入释放 Saga。

### 7.3 优惠券核销

1. 校验并加载券及其活动，活动必须有效且类型为 3。
2. 校验租户、用户归属、状态与有效期；过期券原子更新为 3。
3. 按用户和活动加锁，检查每用户次数上限。
4. 锁定券，原子更新 `1→2`、写核销时间，并创建待发放 grant。
5. 本地提交后走同一发放 Saga。
6. 若券已使用且 grant 仍待发放，允许恢复原发放；若 grant 已发放，拒绝重复核销。

### 7.4 流水累计与释放

1. 拒绝负数 stake；允许零 stake 重试释放。
2. 查询该用户已发放、未过期、未完成且 grant 未扣回的 wagering。
3. 按 `expire_at`、`grant_id` FIFO 排序并锁定首条。
4. 单笔 stake 只计入一个奖励，`accrued_minor` 封顶到 `required_minor`，超出部分不拆分给其他奖励。
5. 先提交累计结果；达到要求后调用 `Release`，释放失败保留 `accrued_minor >= required_minor` 的可重试状态。
6. 下一笔 stake 在首条完成后进入下一条奖励。

### 7.5 Release Saga

1. 校验 grant 属于租户和用户、状态为已发放，wagering 已达标。
2. 锁定 wagering；已完成则幂等成功。
3. 检查 `promo-release:<grantID>`，不存在时创建用户钱包。
4. 调用 `ledger.Post`：同一用户钱包 `bonus_locked(4)` `D`，`available(1)` `C`。
5. 处理 `Post` 的歧义错误，已提交则继续。
6. 条件更新 wagering `1→2`，写释放分录号和时间。

## 8. 并发、重试与错误

- 同一用户充值事件按用户咨询锁串行，保证首充顺序与每用户上限。
- 同一活动核销按用户+活动咨询锁串行，不同券竞争同一上限时不会超发。
- grant/wagering 行锁串行化同一奖励的发放和释放。
- 所有账本调用使用稳定幂等号；重复 `Post` 不改变余额。
- 本地凭证先提交，不在跨 schema 账本调用期间持有未提交的促销写事务。
- 账本不可用时返回带 `promo:` 前缀的错误，不吞错、不跳过、不伪造成功。
- 错误至少区分：参数无效、活动不匹配、达到用户上限、券已使用、券已过期、券不属于该用户、流水未达标、账本不可用。

## 9. 测试设计

测试 helper 显式应用 `db/promo/migrations/001_init.sql` 和 `db/ledger/migrations/001_init.sql`，并在 `public_promo` 补种 `PLATFORM_PROMO_EXPENSE`。数据库不可达时 `t.Fatalf`，不得 `t.Skip`。

覆盖：

1. 首充活动首次充值命中。
2. 首次充值低于门槛后，第二笔不误判首充。
3. 充值送金额规则与每用户次数上限。
4. 同一 `depositOrderID` 重复判定只产生一个 grant 和一笔账本分录。
5. 券重复核销拒绝、过期拒绝、跨用户拒绝。
6. 券核销账本失败后重试恢复且不重复发奖。
7. 多笔 stake 跨次累计，达标后仅释放一次。
8. 多个未完成奖励按 FIFO，单笔 stake 不重复分配。
9. 充值发放账本宕机：保留待发放 grant、余额不变，恢复后恰好一次入账。
10. 释放账本宕机：保留已达标流水、余额不变，恢复后恰好一次解锁。
11. 百分比奖励、固定奖励、上限与溢出边界。
12. 租户隔离与错误状态迁移。

## 10. 审计期接线契约

- 充值入账成功后调用 `EvaluateDeposit`。
- 下注结算且被判定为有效投注后调用 `AccrueTurnover`。
- 当前 `AccrueTurnover` 签名没有注单 ID，调用方必须保证每笔有效投注恰好投递一次；若审计期需要端到端事件幂等，应增加 `betID` 或分配明细表，不能靠重复调用实现幂等。
- 有效投注的结算状态、走盘/撤销、最低赔率和风控过滤由资金/游戏域在调用前完成。
- `Release` 按 grant 全额锁定赠金执行；赠金投注、部分使用与过期回收不在本窗口实现。
- 生产启用前需在账本科目注册表补齐 `PLATFORM_PROMO_EXPENSE`。

## 11. 验收

- `gofmt -l ./internal/promo` 无输出。
- `go vet ./internal/promo/` 通过。
- `go test ./internal/promo/ -count=1` 全绿且无 skip。
- 不运行 `go test ./...`。
- 变更范围仅限 W07 所有权与显式要求的报告。
- 报告包含活动类型、流水规则口径表、验证证据、设计取舍和审计期申请。
