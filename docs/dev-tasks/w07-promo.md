# W07 · 营销活动与优惠引擎

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w07 -b feat/w07-promo origin/main`。

## 目标

建立优惠引擎核心：活动定义（首充/充值送）、优惠券发放与核销、流水要求（打码）累计与判定、奖励入账（经账本，幂等）。本窗口只做纯域逻辑与数据，资金域接线留给审计期。

## 背景文档（先读）

- `博彩平台开发文档/15_营销活动与优惠引擎.md`（活动类型、流水要求、风控限制、核销口径）
- `博彩平台开发文档/11_钱包与账本域.md`（奖金桶/锁定桶语义）
- `db/ledger/migrations/001_init.sql`（`chart_of_accounts` 科目与桶：available/frozen/pending/bonus_locked）
- 代码：`internal/ledger/`（Post/GetBalance 用法，只读）

## 所有权（只能修改）

- 新增 `internal/promo/`、`db/promo/`
- 测试 schema：`promo`、`public_promo`（账本副本）、`promo_ledger_down`

## 交付物

1. 迁移 `db/promo/migrations/001_init.sql`：
   - `promo_campaigns`（类型：1首充 2充值送 3优惠券；状态；门槛/奖励规则 jsonb；起止时间；每用户次数上限）；
   - `promo_coupons`（code 唯一、campaign_id、user_id 可空、状态 1未用 2已用 3过期）；
   - `promo_grants`（user/campaign/coupon、奖励金额、状态 1待发放 2已发放 3已扣回、journal_no）；
   - `promo_wagering`（grant_id、required_minor、accrued_minor、status）——流水要求累计。
2. `internal/promo`：
   - `EvaluateDeposit(ctx, lg, tenantID, userID, currency, amountMinor, depositOrderID)`：判定首充/充值送是否命中 → 创建 grant（幂等键 `promo:<depositOrderID>:<campaignID>`）→ 账本入 bonus_locked 桶（分录号 `promo-grant:<grantID>`）；
   - `RedeemCoupon(ctx, lg, tenantID, userID, code)`；
   - `AccrueTurnover(ctx, tenantID, userID, stakeMinor)`：累加该用户未完成流水，达标则 `Complete`（解锁接口留给审计期接线，本窗口实现 `Release` 分录：bonus_locked → available，分录号 `promo-release:<grantID>`）；
   - 所有入账经 `internal/ledger`，幂等号如上；失败可重试。
3. 测试：首充命中/不命中；每用户次数上限；同 depositOrderID 重复 Evaluate 不重复发奖；优惠券重复核销拒绝/过期拒绝；流水累计跨多笔下注达标释放；账本宕机→重试恢复（`promo_ledger_down`）。

## 接口契约（审计期接线用）

- 资金域调用点：充值入账成功后调用 `EvaluateDeposit`；下注成功后调用 `AccrueTurnover`（不在本窗口改 deposit/game）。
- 入账全部走钱包 `bonus_locked` 桶（bucket=4，先以 ledger chart 为准核对）。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/promo` 无输出
- `go vet ./internal/promo/`
- `go test ./internal/promo/ -count=1` 全绿且不 skip

## 禁止

- 不改 `internal/ledger`、deposit/game 包；不实现活动后台 UI；不新增第三方依赖；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w07-report.md`；附活动类型与流水规则口径表。
