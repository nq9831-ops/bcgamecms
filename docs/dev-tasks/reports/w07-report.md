# W07 营销活动与优惠引擎交付报告

## 1. 交付范围

- 工作树：`/Users/hc/Documents/bcgame-w07`
- 分支：`feat/w07-promo`
- 基线：`e02eb32`
- 状态：实现、规则测试与静态检查完成；主线验收时由主代理复核、代写报告并提交（窗口代理未自行写报告）。

本窗口完成：

1. 新增 `db/promo/migrations/001_init.sql`，建立活动、充值事件、优惠券、赠金 grant、打码流水五张表。
2. 新增 `internal/promo`，实现充值活动判定、优惠券核销、赠金发放、流水累计与释放四个核心流程。
3. 全部资金变动经冻结的 `internal/ledger.Store` 完成，未修改账本包、账本迁移、配置包、CI、依赖文件或路线图。
4. 真实 PostgreSQL 回归测试覆盖首充口径、每用户上限、幂等重放、并发竞争、账本宕机恢复与溢出边界。

未实现：后台 UI、活动审批流、预算/库存、风控过滤、赠金过期回收，以及充值域/游戏域的调用接线（属审计期接线范围）。

## 2. 数据模型

迁移文件使用 `BEGIN; ... COMMIT;`，表名不硬编码 schema，同 schema 关联使用外键，跨 schema 只存业务 ID。

| 表 | 主键/唯一键 | 说明 |
| --- | --- | --- |
| `promo_campaigns` | `id`；`UNIQUE(tenant_id, code)` | 活动类型 1 首充 / 2 充值送 / 3 优惠券；状态 1 草稿、2 待审、3 进行中、4 暂停、5 结束、6 拒绝；`end_at > start_at`、`per_user_limit > 0` |
| `promo_deposit_events` | `id`；`UNIQUE(tenant_id, deposit_order_id)` | 每笔成功充值只登记一次；同键不同用户/币种/金额视为冲突 |
| `promo_coupons` | `id`；`code UNIQUE` | 状态 1 未使用 / 2 已使用 / 3 已过期；未指定用户的券由首次有效核销者占用 |
| `promo_grants` | `id`；`UNIQUE(tenant_id, idempotency_key)`；`UNIQUE(coupon_id)`；`journal_no UNIQUE` | 奖励快照；状态 1 待发放 / 2 已发放 / 3 已扣回 |
| `promo_wagering` | `grant_id` 主键并引用 `promo_grants` | `0 <= accrued_minor <= required_minor`；状态 1 进行中 / 2 已完成，完成态强制有释放分录号与时间 |

幂等键与分录号：

- 充值发放幂等键：`promo:<depositOrderID>:<campaignID>`
- 券发放幂等键：`promo:coupon:<couponID>:<campaignID>`
- 发放分录号：`promo-grant:<grantID>`
- 释放分录号：`promo-release:<grantID>`

## 3. 活动规则与判定口径

`rules` 为不可变 JSON 快照，创建 grant 时解析并快照，后续改规则不影响已发奖励。

| 规则 | 口径 |
| --- | --- |
| 触发金额 | `min_amount_minor <= 金额`；`max_amount_minor=0` 表示不设上限 |
| 首充口径 | 按用户在促销域串行登记事件，首条成功充值事件即占首充位；低于门槛的首充仍占位，第二笔不会误判首充 |
| 每用户上限 | 同一活动对同一用户已建 grant 数（含待发放、已扣回）达到 `per_user_limit` 即跳过 |
| 奖励计算 | `fixed` 用正数 `fixed_minor`；`percent` 用 `1..10000` 的 `percent_bp`，`base*bp/10000` 向下取整；均受 `max_reward_minor` 上限，结果必须大于零 |
| 打码要求 | `required_minor = reward_minor * turnover_multiple`；倍数为 0 时发放后立即释放 |
| 有效期 | grant `expire_at = 事件时间 + expire_seconds`；券 grant 以核销时间起算；过期 grant 不再累计流水 |
| 优惠券 | 仅类型 3 活动、仅固定奖励；活动必须 `status=3` 且在时间窗内；过期券原子更新为 3 后拒绝 |

金额全程整数最小单位，时间全程 UTC；百分比与打码乘法均做 `int64` 溢出检查（`reward > MaxInt64/bp`、`reward > MaxInt64/multiple`）。

## 4. 核心流程（本地凭证先行 Saga）

统一模式：先提交本地凭证（事件、待发放 grant、待释放流水），再用稳定分录号调用账本；`Post` 报错后以 `JournalExists` 判定已提交真值，最后条件更新本地状态。任何跨 schema 账本调用期间不持有未提交的促销写事务。

### 4.1 EvaluateDeposit

1. 校验租户、用户、币种、正金额与账本入参。
2. 本地事务内按 `tenant+user` 获取咨询锁（`hashtextextended(...,17)`），串行化同一用户事件登记。
3. 幂等登记 `promo_deposit_events`；重放时校验用户/币种/金额一致，否则 `ErrDepositEventConflict`。
4. 查询 `status=3` 且时间窗内的类型 1/2 活动，按 `code,id` 稳定顺序判定金额窗口与首充条件。
5. 按 `tenant+user+campaign` 获取咨询锁（`...,23`）后统计用户 grant 数，达到上限跳过。
6. 事务内创建待发放 grant 与打码流水，提交本地凭证。
7. 提交后逐 grant 执行发放 Saga；部分活动失败时返回已发放结果并聚合错误（`errors.Join`），重放只恢复该充值事件下的待发放 grant。

### 4.2 发放 Saga（issueGrant）

1. `FOR UPDATE` 锁定 grant；已发放则只补一次零打码立即释放；已扣回不再发放。
2. 检查 `promo-grant:<grantID>` 是否已提交；不存在时创建用户钱包与 `PLATFORM_PROMO_EXPENSE` 平台费用账户，`Post`：费用科目 `D`、用户 `bonus_locked(4)` `C`。
3. `Post` 报错后复查分录；已提交继续，未提交保留待发放状态返回 `ErrLedgerUnavailable`。
4. 条件更新 `1→2` 写 `issued_at`；打码要求为零时进入释放 Saga（发放已提交后才执行，重放可恢复中断的立即释放）。

### 4.3 RedeemCoupon

1. 加载券与活动快照；已过期拒绝并把券置 3；已使用只能恢复原待发放 grant。
2. 本地事务内按 `tenant+user+campaign` 咨询锁 + 券行 `FOR UPDATE`，重读券状态与核销时间（数据库时钟）。
3. 校验归属用户、活动类型/状态/时间窗、每用户上限；核销用条件更新 `1→2` 占用券（公共券由首次核销者占用）。
4. 创建待发放 grant 与打码流水并提交，随后走统一发放 Saga。
5. 已发放或已扣回的 grant 再次核销返回 `ErrCouponAlreadyRedeemed`，不重复发奖。

### 4.4 AccrueTurnover 与 Release

1. 拒绝负数 stake；`stakeMinor=0` 用于恢复一次已达标但释放失败的流水。
2. 按 `tenant+user` 咨询锁后，选出已发放、未过期、打码进行中的 grant，按 `expire_at,grant_id` FIFO 排序，`FOR UPDATE OF w` 锁定首条。
3. 单笔 stake 只计入一个 grant，`accrued` 封顶到 `required`，超出部分丢弃不拆分。
4. 先提交累计结果；达标后调用 Release，失败保留已达标可重试状态（`ErrWageringIncomplete` 仅在未达标时返回）。
5. Release：锁定 grant+wagering，已完成幂等成功；检查 `promo-release:<grantID>`，`Post`：同一用户钱包 `bonus_locked(4)` `D`、`available(1)` `C`；最后条件更新 wagering `1→2` 写释放分录号。

## 5. 并发与重试保障

- 同一用户充值事件由 `tenant+user` 咨询锁串行，保证首充顺序与上限不超发。
- 不同券竞争同一用户上限时由 `tenant+user+campaign` 咨询锁串行；不同用户抢同一公共券由券行锁串行。
- grant/wagering 行锁串行化同一奖励的发放与释放；条件更新（`WHERE status=...`、`WHERE accrued_minor=...`）保证并发下只有一个调用推进状态。
- 所有账本调用使用稳定幂等号；`Post` 歧义错误（返回错误但已提交）由 `JournalExists` 恢复，余额恰好变动一次。
- 账本不可用返回 `promo:` 前缀错误，不吞错、不伪造成功；本地凭证保证恢复后继续推进。

## 6. 验证证据

执行命令（在 `/Users/hc/Documents/bcgame-w07`，真实 PostgreSQL，串行）：

```bash
export PATH="/opt/homebrew/bin:$PATH"
gofmt -l ./internal/promo
go vet ./internal/promo/
go test ./internal/promo/ -count=1
```

结果：

```text
gofmt：无输出
go vet：通过
ok  	bcgame/internal/promo	6.980s
```

- 顶层测试 75 个，含子测试共 160 个运行，全部通过，无 `t.Skip`。
- 测试独立使用 `promo`、`public_promo`、`promo_ledger_down` schema，不与其他窗口共享；`go.mod`/`go.sum` 无改动。
- 覆盖重点：首充占位、每用户上限（含跨券并发）、重复事件/重复核销幂等、部分活动失败恢复、账本宕机后恢复恰好一次入账/解锁、FIFO 与单笔不拆分、MaxInt64 边界、过期 grant 排除、并发累计与直接释放收敛。

## 7. 提交记录

- `feat(promo): 营销活动与优惠引擎核心实现`（本报告与实现一并由主线代提交，窗口代理未自行提交）

## 8. 部署前置与审计期申请

1. **账本科目前置（同 W05）**：冻结的 `db/ledger/migrations/001_init.sql` 未注册 `PLATFORM_PROMO_EXPENSE`。测试账本副本已显式补种；生产启用前必须由账本所有者补充该科目及平台账户 provisioning，本窗口未改账本迁移。
2. **接线契约**：充值入账成功后调用 `EvaluateDeposit`；有效投注结算后调用 `AccrueTurnover`。当前 `AccrueTurnover` 无注单 ID，调用方必须保证每笔有效投注恰好投递一次；若需端到端事件幂等，应增加 `betID` 或投递明细表。
3. **有效投注口径**：走盘/撤销、最低赔率、风控过滤由资金/游戏域在调用前判定，本窗口不做。
4. **边界**：赠金投注消耗、部分使用、过期回收、活动审批与预算/库存均不在本窗口；`Release` 仅按 grant 全额执行。
