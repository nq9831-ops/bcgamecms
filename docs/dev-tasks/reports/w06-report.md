# W06 完成报告：游戏内核扩展

## 1. 分支与工作区

- 分支：`feat/w06-game-kernel`
- worktree：`/Users/hc/Documents/bcgame-w06`
- 基线：`origin/main` @ `e02eb32`（已包含 `98eb359` 的 02 契约与结算扫单）

## 2. 交付清单

### 2.1 回合状态机

新增 `internal/game/round.go`：

- `CreateRound`：创建状态 `1` 排期回合，校验桌台、类型、局号与开/封盘时间。
- `OpenRound`：`1 → 2`。
- `LockRound`：`2 → 3`；封盘后新注单被拒绝。
- `DrawRound`：`3 → 4`，记录 `result_code`、`result_meta`、`draw_at`。
- `SettleRound`：`4 → 5 → 6`，逐笔评估并调用既有 `SettleBet`；单笔失败不阻塞其他注单，未完成时保留状态 `5` 供重试，已记录 intent 的账务失败可由结算扫单补齐。
- `CancelRound`：`1/2/3 → 7`，使用 `refund:<bet_id>` 幂等退款，并将注单/投注项置为取消。
- `VoidRound`：先使用 `void:<bet_id>` 逐笔冲正，全部成功后才执行 `6 → 8`；冲正失败时保留状态 `6`，可补足余额后重试。
- 所有迁移均使用 `WHERE status = <from>` 条件更新；非法迁移返回 `ErrInvalidRoundTransition`，不存在返回 `ErrRoundNotFound`。

迁移总览：

| 当前状态 | 操作 | 目标状态 | 资金动作 | 重试语义 |
|---|---|---|---|---|
| 1 排期 | `OpenRound` | 2 可下注 | 无 | 非法重复迁移报错 |
| 2 可下注 | `LockRound` | 3 封盘 | 无 | 封盘后拒绝新注 |
| 3 封盘 | `DrawRound` | 4 开奖中 | 无 | 记录结果与时间 |
| 4 开奖中 | `SettleRound` | 5 结算中 | 无 | 开始逐笔结算 |
| 5 结算中 | `SettleRound` | 6 已结算 | 逐笔 `SettleBet` | 失败注单保留，可重试；已记录 intent 的账务失败可由扫单补齐 |
| 1/2/3 | `CancelRound` | 7 取消 | `refund:<bet_id>` 解冻退回可用余额 | 状态先封 7，重复调用继续未完成退款 |
| 6 已结算 | `VoidRound` | 8 作废 | `void:<bet_id>` 冲正 | 先完成全部冲正再封 8；失败保留 6 可重试 |

### 2.2 桌台与限额

新增 `db/game/migrations/003_tables.sql`：

- `game_tables`：`id`、`tenant_id`、`game_id`、`currency`、`min_bet_minor`、`max_bet_minor`、`status`、`odds_config`。
- `bet_idempotency.request_json` / `request_hash`：固化原始下注请求，用于同 key 重试冲突校验与孤儿冻结退款。
- 注单后台查询索引：租户+回合、租户+用户、租户+状态、租户+时间。
- 补齐 `bet_items.prize_tier` 列以符合 28 号契约。

`PlaceBet` 签名保持不变，新增校验：

- 回合必须为可下注且桌台一致；空 `table_id` 时沿用回合桌台。
- 桌台必须存在且开台。
- 游戏、币种必须匹配。
- 注额必须位于桌台最小/最大限额内。
- 同 `idempotency_key` 重试必须匹配持久化的 canonical 请求指纹；已落注或冻结后的参数冲突直接拒绝。
- 冻结已提交但注单缺失的重试仍会复验桌台与骰宝选择；无效时使用原始请求退款并清理 claim。

### 2.3 插件 manifest

新增 `internal/plugin/plugin.go`：

- `LoadFile`：读取 JSON，反序列化为 `game.Manifest`，调用 `Validate()` 后注册。
- `Registry`：按 `game_id` 保存 manifest 与不透明 `config`，拒绝重复注册。
- 非法 JSON、缺失必需能力、非法配置 JSON 均在加载/注册阶段拒绝。
- `game.Manifest` 与 `game.Family` 增加 JSON tags。

### 2.4 官方骰宝游戏

新增 `internal/game/dice.go`：

- `Evaluate(selection, resultCode) (win bool, payout int64)` 纯函数。
- 支持 `big/small/odd/even` 及 `大/小/单/双`。
- 三个点数范围 `1..6`；支持 `1,2,3` 与 `123` 形式。
- 豹子对大小、单双全部通杀。
- 赔率常量集中为 `DiceEvenMoneyPayoutMultiplier = 2`。

赔率表：

| 选项 | 命中条件 | 豹子 | 净赔率 | 含本金派彩倍数 |
|---|---|---|---|---|
| 大 `big` | 点数总和 11–17 | 不命中，输 | 1:1 | 2× |
| 小 `small` | 点数总和 4–10 | 不命中，输 | 1:1 | 2× |
| 单 `odd` | 点数总和为奇数 | 不命中，输 | 1:1 | 2× |
| 双 `even` | 点数总和为偶数 | 不命中，输 | 1:1 | 2× |

说明：任务给定的 `Evaluate` 签名不包含注额，因此返回值为“含本金派彩倍数”；`SettleRound` 以 `stake × multiplier` 得到最小单位派彩额。

### 2.5 注单后台只读查询

新增 `internal/game/bet_query.go`：

- `ListBets(ctx, tenantID, filter)`：按租户、回合、用户、游戏、桌台、状态、时间范围过滤，按 `placed_at DESC, id DESC` 游标分页，默认 100、上限 500。
- `GetBet(ctx, tenantID, betID)`：返回注单快照与全部 `bet_items`。
- 游标使用 base64url 编码的 `(placed_at, id)`，非法游标明确报错。
- 所有查询强制租户隔离。

### 2.6 测试

新增：

- `internal/game/dice_test.go`
- `internal/game/table_test.go`
- `internal/game/round_test.go`
- `internal/game/bet_query_test.go`
- `internal/plugin/plugin_test.go`

覆盖：

- 全部合法状态迁移与代表性非法迁移。
- 封盘后拒单、取消退款幂等、已结算作废冲正（赢/输两条账务路径）。
- `PlaceBet` 与封盘/取消的并发串行化，以及并发重复 `SettleRound`/`CancelRound` 的幂等收敛。
- 作废冲正失败后保留已结算态并可重试；冻结已提交但注单缺失且回合已取消时，使用原始请求退款并清理 claim。
- 同 key 参数冲突（已落注/未落注）拒绝且不移动资金；冻结重试复验桌台状态。
- 单笔结算失败隔离、失败后扫单补齐。
- 桌台最小/最大限额、停桌、游戏/币种不匹配。
- 骰宝大小单双、豹子通杀、中文选项、非法结果与非法选择写入前拒绝。
- 注单过滤、游标分页、租户隔离、详情投注项。
- manifest 正常加载、非法 manifest、重复注册。

## 3. 验证证据

本机 `127.0.0.1:54329` 未监听，验证使用本机 Postgres 5432，通过环境变量注入，未修改默认测试 DSN：

```bash
export TEST_GAME_DATABASE_URL='postgres://hc@127.0.0.1:5432/bcgame_test?sslmode=disable&search_path=game'
export TEST_LEDGER_DATABASE_URL='postgres://hc@127.0.0.1:5432/bcgame_test?sslmode=disable&search_path=public_game'
```

执行结果：

```text
$ gofmt -l ./internal/game ./internal/plugin
（无输出）

$ go vet ./internal/game/ ./internal/plugin/
（无输出，退出码 0）

$ go test ./internal/game/ ./internal/plugin/ -count=1
ok  	bcgame/internal/game	2.297s
ok  	bcgame/internal/plugin	0.239s

$ go test -v ./internal/game/ ./internal/plugin/ -count=1
ok  	bcgame/internal/game	2.687s
ok  	bcgame/internal/plugin	0.250s
PASS
（无 SKIP）

$ go test -race ./internal/game/ ./internal/plugin/ -count=1
ok  	bcgame/internal/game	3.924s
ok  	bcgame/internal/plugin	1.469s
```

既有 24 个顶层用例全部保留通过；W06 新增 30 个顶层用例，共 54 个顶层用例通过（不含子测试）。

## 4. 偏差与设计取舍

- `Evaluate` 按任务签名返回派彩倍数而非注额相关的最终金额；最终金额在 `SettleRound` 内乘以注额计算。
- `PlaceBet` 在本地事务中锁定回合行并持有到冻结与注单提交，使封盘、取消、开奖和结算不会越过尚未完成的下注。
- `CancelRound` 先把回合封为取消态，再逐笔退款，避免退款期间继续产生新注；退款失败时重复调用可继续。
- `VoidRound` 采用“先冲正、后封终态”的 `6 → 8`：赢单追回净利润，输单从平台收入退回本金，不修改历史分录；失败时保留状态 `6`。
- 骰宝选择与开奖结果分别在 `PlaceBet`/`DrawRound` 写入前校验，避免无法评估的数据进入结算流程。
- `PlaceBet` 保持原签名；空桌台参数兼容为回合桌台。
- `bet_idempotency` 持久化 canonical 请求 JSON 与 SHA-256 指纹：同 key 重试以首次请求为准，参数冲突直接拒绝，孤儿冻结退款也使用原始请求而非重试参数。
- 冻结已提交但注单缺失的重试会复验桌台与骰宝选择；重试时发现回合已不可下注，则退回冻结资金并清理 claim。
- 并发取消均通过幂等状态迁移进入退款流程，由 `refund:<bet_id>` 保证账务幂等；`OpenRound` 在事务内锁定桌台并复验开台状态，避免桌台状态检查与开台之间被并发修改。
- 未实现 WASM 运行时、真实 RNG 服务或任何第三方依赖；未修改 `internal/ledger`。

## 5. 遗留项 / 需要 lead 处理的申请

- 无冻结区修改、无新增依赖、无跨窗口接线申请。
- 本地验证使用 Postgres 5432 环境变量；CI/验收环境继续使用文档规定的 54329 默认 DSN 即可。
