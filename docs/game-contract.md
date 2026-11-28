# 游戏契约 M2 子集（对齐 02 v2.2）

本文是本仓库已实现的游戏契约，范围仅为 02 号《游戏插件规范与统一接口》v2.2 的
**M2 最小子集**：即时局（A1）· 固定赔率（B1）· 单人（C1）。字段命名与状态值以
28 号《数据库设计总纲》§7.3~7.4 为准；未实现部分见文末「后续」。

## 1. 范围与章节映射

| 02 v2.2 | 本仓库落点 |
|---|---|
| §2.6 能力声明与内核加载 | `internal/game/contract.go` 的 `Manifest.Validate` |
| §4.3 幂等 | `bet_idempotency`、`settle:<bet_id>` 分录、结算意图参数比对 |
| §6.2 可结算窗口 `Round` | `rounds` 表（仅 A1 即时局） |
| §6.3 `Bet` / `BetItem` / `Win` | `bets`、`bet_items`、`bets.total_payout_minor` |
| §6.5 插件接口 | 未实现（无 Protobuf/WASM） |
| §6.6 Host API | 未实现 |

## 2. 状态机（28 §7.3 / §7.4）

`rounds.status`：1 排期 · 2 可下注 · 3 封盘 · 4 开奖中 · 5 结算中 · 6 已结算 ·
7 取消 · 8 作废。M2 只使用 2（可下注）；常量见 `RoundStatus*`。

`bets.status`：1 待确认 · 2 已接受 · 3 拒绝 · 4 已结算 · 5 已取消 · 6 已冲正。
M2 使用 2 → 4；常量见 `BetStatus*`。`RoundKind` 为 1 即时 / 2 手牌 / 3 连续窗口
（目前只实现 1）。

## 3. 下注时序（PlaceBet）

1. 校验 `stake > 0`，round 必须为 2（可下注）；同键重试跳过此步以自愈。
2. `INSERT bet_idempotency` 抢占本地凭证（`bet_id` 在动钱前生成）。
3. 冻结注额：ledger 分录号 `bet:<bet_id>`（available↓ / frozen↑）。
4. 本地事务写入 `bets`（status=2）与 `bet_items`（status=1 未结算）。

崩溃窗口：凭证已落、分录未落 → 同键重试补齐；分录已落、bets 未落 → 同键重试
凭 `JournalExists("bet:<bet_id>")` 跳过冻结、只补行。账本故障时凭证保留，余额不动。

## 4. 结算时序（SettleBet）

1. 读取注单；status=4 直接返回 nil（可重入）；status≠2 拒绝；赢单 `payout < stake`
   拒绝。
2. **先落结算意图** `bet_settlements(bet_id PK, tenant_id, win, payout_minor)`；
   冲突插入不覆盖，读回比对，参数不一致返回 `settlement intent mismatch`。
3. 分录号 `settle:<bet_id>` 幂等；`JournalExists` 为跨 schema 真值，已存在则不再记账。
4. 本地事务：`bets.status=4`、`total_payout_minor`、`net_win_minor`、`settled_at`；
   `bet_items.status` 2 赢 / 3 输并回填 `payout_minor`。

崩溃窗口：意图已落、分录未落 → 可扫单补账；分录已落、status 未落 → 扫单只翻状态，
`settle:<bet_id>` 保证不重复派彩。

## 5. 结算补单扫单（SweepUnfinishedSettlements）

扫描 `bets.status=2 JOIN bet_settlements`（按 bet_id 排序，limit 默认 100），逐单
重放 `SettleBet`；成功 `Finalized++`，失败 `Errors++` 并继续，返回最后一个错误。
扫单不新增派彩路径，只重放既有结算；无意图的 status=2 注单不会被扫到。

## 6. 数据字段映射

`Round`（§6.2）↔ `rounds`：`round_id`→`id`，`kind`→`kind`，`table_id`→`table_id`，
`round_no`→`round_no`，`status`→`status`，`opened_at/lock_at/draw_at` 同名，
`result_code/result_meta` 同名。`total_stake`、`bet_count`、`game_id`、`session_id`、
`evidence_hash`、`rule_version` 未落列（聚合或后续）。

`Bet`（§6.3）↔ `bets`：`bet_id`→`id`，`player_id`→`user_id`，`round_id`→`round_id`，
`round_kind`→`round_kind`，`game_id`→`game_id`，`currency`→`currency`，
`amount`→`total_stake_minor`，`status`→`status`，`placed_at`→`placed_at`。
`transaction_id`（厂商侧交易号）在 M2 由请求级 `idempotency_key` 承担（存 `bet_idempotency`）。
`is_free_spin`、`parent_transaction_id`、`device_id`、`client_ip` 未落列。

`BetItem` ↔ `bet_items`：`bet_type/selection` 同名，`stake`→`stake_minor`，
`odds`→`odds_snapshot`，派彩状态与金额→`status/payout_minor`；`prize_tier` 属 B3，未落。

`Win`（§6.3）↔ `bets.total_payout_minor`（含本金总额）+ `bet_items.payout_minor`；
`win_type` 仅有 normal（B1），`pool_id` 属 B6，未落；`win_seq` 不落（M2 单次派彩）。

## 7. Manifest 子集与校验

```yaml
spec:
  family:
    lifecycle: A1
    settlement: [B1]      # 顺序即计算顺序
    participation: C1
  capabilities:
    - round.lifecycle
    - bet.validate
```

`Manifest.Validate` 严格落实 §2.6 表：GameID 非空；lifecycle∈A1/A2/A3/A4；
participation∈C1/C2/C3；settlement 非空且∈B1..B6。声明 A2 必须含
`issue.schedule`、`issue.settle`；A3 必须含 `table.join`、`table.leave`、
`hand.actions`、`hand.snapshot`；A4 必须含 `tick.settle`；含 B2 必须含
`paytable.evaluate`；含 B6 必须含 `jackpot.contribute`。C2 在 §2.6 无明示能力名，
只校验分类值、不额外要求能力。缺失能力按名称一次性报错。

## 8. 幂等口径

- 请求幂等（§4.3）：`(tenant_id, idempotency_key)` 唯一，首次响应绑定 `bet_id`；
  同键不同注额/选项不新建注单（M2 未比对请求体，见「后续」）。
- 资金幂等：`bet:<bet_id>`（冻结）与 `settle:<bet_id>`（派彩）分录号唯一。
- 结算幂等：`bet_settlements` 单行即唯一参数集，重放仅允许完全一致的 win/payout。
- 金额一律 `int64` 最小单位；错误统一 `game: ...` 前缀。

## 9. 后续（本仓库未实现）

- A2 期号（`issue.*`、`OnIssue*`、禁止复用 rounds）；A3 牌桌（tables/seats/hands/
  pots、`OnHand*`）；A4 连续窗口（`tick.settle` 批量结算）。
- B2 赔率表、B3 奖级/浮动奖两阶段派彩、B4 边池与抽水、B5 番型积分、B6 奖池计提。
- C2 带入带出与座位资金校验；C3 多人参与/捕鱼竞速。
- §4.3 的同键不同请求体冲突检测（409）：M2 同键重试直接返回首次 `bet_id`。
- Protobuf 数据契约与 `GamePlugin` 服务（§6.5）、WASM 运行时、Host API（§6.6）、
  M3 无缝钱包开放接口（§5）。
