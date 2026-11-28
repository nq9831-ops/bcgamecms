# W08 代理佣金与 VIP 体系完成报告

## 1. 交付清单

### 数据迁移

- `db/agent/migrations/001_init.sql`
  - `agents`：租户复合主键、父代理、邀请码、状态、佣金口径；同 schema 复合父外键；禁止自父；邀请码租户内唯一。
  - `commission_plans`：层级、流水/NGR 口径、基点费率、生效区间；费率限制 0–10000bp。
  - `commission_records`：周期、币种、基数、上期/下期结转、费率快照、金额、状态、journal_no；同代理同周期同币种唯一。
- `db/vip/migrations/001_init.sql`
  - `vip_tiers`：等级、名称、累计流水门槛、返水费率、JSON 权益。
  - `vip_members`：会员等级、累计流水、币种、更新时间。
  - `rebate_records`：同租户同注单唯一，保存用户、币种、投注额、费率/金额快照、状态和 journal_no。

### 代理域 `internal/agent/`

- `store.go`：租户 Store 与 `CommissionSource` 期间聚合接口。
- `bind.go`：`Bind`；根代理为第 1 级，最多 5 级；拒绝自邀请、改绑、缺失/非 ACTIVE 父代理和成环；同父重试幂等。
- `commission.go`：`CalculateCommission` 纯计算。
- `compute.go`：`ComputeCommission`；严格 ISO 周解析、周期开始时点方案选择、幂等快照和 NGR 结转。
- `settle.go`：`SettleCommission`；账本幂等结算与崩溃重试。
- 测试：`store_test.go`、`bind_test.go`、`commission_test.go`、`settle_test.go`。

### VIP 域 `internal/vip/`

- `store.go`：租户 Store。
- `tier.go`：`EvaluateTier`；累计流水取历史最大值，等级取历史最高值。
- `rebate.go`：`CalculateRebate` 纯计算与 `Rebate` 注单幂等入账。
- 测试：`store_test.go`、`tier_test.go`、`rebate_test.go`。

## 2. 计算与业务口径

### 代理佣金

- 流水口径：`base = PeriodTotals.TurnoverMinor`，不允许负流水，不承接 NGR 负数。
- NGR 口径：`base = PeriodTotals.NGRMinor`；`effective = base + carryIn`。
  - `effective <= 0`：佣金为 0，`carryOut = effective`。
  - `effective > 0`：`amount = floor(effective × rateBP / 10000)`，`carryOut = 0`。
- 费率允许 0–10000bp；使用 `math/big` 完成中间乘法，避免 int64 中间溢出；金额均为整数最小单位。
- 周期严格使用 UTC ISO 周 `YYYY-Www`，按周期周一 00:00 UTC 选择已生效方案。
- NGR 结转按 `tenant + agent + currency + basis` 隔离，只承接紧邻上一 ISO 周；已有历史而上一期缺失时拒绝跳期计算，避免逆周期补算漏掉亏损。
- 佣金计算幂等键为 `tenant + agent + period + currency`。未传币种且同周期只有一条已有记录时直接重放，不依赖期间聚合源；同周期存在多币种快照时必须显式传入币种，避免误取其他币种。首次计算通过聚合结果取得币种，显式币种与聚合结果不一致时拒绝。
- `CommissionSource` 是防对打边界：实现方必须只聚合已结算有效投注，排除代理内部对打、和局、撤销、低赔率及风控标记用户。本窗口不直接读取 game 表。

### VIP 与返水

- VIP 累计流水保存历史最大值，已达成等级只升不降；首次并发升级通过先占位会员行、再 `FOR UPDATE` 锁行避免唯一键竞态。会员币种显式传入时使用该币种，省略时兼容默认 CNY；已有会员不允许切换币种。
- 返水：`amount = floor(stakeMinor × rebateBP / 10000)`；投注额必须为正，费率快照取自返水请求处理时的会员等级。可显式传入注单币种，必须与会员币种一致，防止错币种返水。
- 同租户同 `betID` 重复请求返回原记录；用户、币种或投注额不一致返回冲突。
- `betID` 必须使用 game `bets.id` 的全局唯一值。已核实 `db/game/migrations/001_init.sql` 的 `bets.id` 为全局主键，`002_settlements.sql` 的 `bet_id` 也为全局主键，因此满足任务书固定的 `rebate:<betID>` 幂等号契约。
- 0bp 或 floor 后为 0 的返水只完成本地结算状态，不产生账本 journal。

## 3. 账本 Saga 与科目

### 佣金

1. `ComputeCommission` 先提交 status=1 的本地快照。
2. `SettleCommission` 锁记录，使用 `commission:<recordID>`。
3. 非零金额检查 `ledger.JournalExists`；不存在则通过 `ledger.Post` 记账。
4. Post 返回错误后再次检查 journal，处理“账本已提交但响应丢失”的歧义。
5. 条件更新 status=1→2；重复结算、取消 context 后重试、预提交 journal 后补状态均不会重复入账。

### 返水

1. 先提交 status=1 的注单凭证，账本故障时凭证仍保留。
2. 第二阶段重新锁凭证，使用 `rebate:<betID>`，重复执行相同的 journal 检查与歧义恢复。
3. 条件更新 status=1→2；并发同注单只产生一条 journal 和一条返水入账。

### 科目使用

| 业务 | 借方 | 贷方 | 说明 |
|---|---|---|---|
| 佣金发放 | `PLATFORM_REVENUE.available` | 代理 `USER_WALLET.available` | 正式费用科目尚未落库，经确认暂借 |
| VIP 返水 | `PLATFORM_REVENUE.available` | 用户 `USER_WALLET.available` | 正式活动费用科目尚未落库，经确认暂借 |

未修改 `internal/ledger/` 或 `db/ledger/`，未直接更新余额表，未新增第三方依赖。

## 4. 验证证据

执行环境：Go 1.27.4，PostgreSQL 17，测试库 `127.0.0.1:54329/bcgame_test`。业务与账本分别使用 `agent/public_agent`、`vip/public_vip` 独立 schema；集成测试真实连库，不可达时失败而非 skip。

```bash
export PATH="/opt/homebrew/bin:$PATH"
cd /Users/hc/Documents/bcgame-w08
gofmt -w ./internal/agent ./internal/vip
gofmt -l ./internal/agent ./internal/vip
go vet ./internal/agent/ ./internal/vip/
go test ./internal/agent/ ./internal/vip/ -count=1
```

结果：gofmt 检查无输出，go vet 无诊断，两个包测试均通过。最终 JSON 事件统计为 `passed_tests=54 skipped=0 failed=0`（含子测试）；VIP 并发回归另连续运行 10 次通过。独立代码审查经三轮修复与复审，最终未发现 Critical/Important 阻断问题。

覆盖的关键测试包括：

- 绑定幂等/不可改绑、自邀请、父代理状态、五级上限、成环。
- 佣金 0/10000bp、流水 floor、正/负 NGR、负结转与抵扣、非法输入。
- 佣金周期费率、ISO 周、重复计算（聚合源故障仍可重放）、多币种结转隔离、拒绝 NGR 跳期、非 ACTIVE 代理和缺方案。
- 佣金重复结算、账本已提交补状态、取消 context 后重试、零金额、冲正拒绝。
- VIP 999/1000/5000 边界、不降级、租户隔离、首次并发升级、显式 USD 会员与币种变更拒绝。
- 返水 floor、0/10000bp、重复/冲突注单、零返水、无会员、账本故障续结、已提交 journal 补状态、并发同注单、USD 入账与错币种拒绝。

## 5. 偏差、申请与审计期接线

### 已确认的设计取舍

- 代理和 VIP 数据补充 `tenant_id`；佣金和返水补充 `currency`，按租户隔离。
- 佣金期间数据通过注入 `CommissionSource` 提供，不越权创建或查询 game 测试表。
- 正式佣金/活动费用科目缺失，暂借 `PLATFORM_REVENUE`。

### 需要 lead 处理

1. 在账本正式科目落地后，将暂借分录迁移到 `COMMISSION_PAYABLE`、`PLATFORM_FEE_EXPENSE`、`PLATFORM_PROMO_EXPENSE`，并明确计提、发放和冲正的两阶段账务。
2. 审计期实现 `CommissionSource`，接入有效投注/NGR 聚合与风控排除规则。
3. 审计期配置每周结算任务；按代理、币种、口径连续周期显式传入币种调用 `ComputeCommission` 后再调用 `SettleCommission`，失败重试不得跳期。
4. 注册流程初始化 VIP 会员并确保 tenant 的 level=0 配置存在，传入租户基础币种；注单结算且满足有效投注条件后调用 `Rebate`，传入全局 `bets.id` 与相同币种。
5. 本窗口未改 game/deposit，未添加 HTTP 路由或事件订阅。

## 6. 分支与工作树

- 基线：`origin/main` @ `e02eb32fbd2d602a3b34b72d0ce592a8a80737b8`
- 分支：`feat/w08-agent-vip`
- worktree：`/Users/hc/Documents/bcgame-w08`
- 未创建 commit，未 push，未合并 main。
