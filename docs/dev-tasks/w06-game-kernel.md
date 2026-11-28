# W06 · 游戏内核扩展（回合状态机 / 桌台 / 官方游戏 / 注单后台）

> **前置：main 必须已包含第 2 轮提交（02 契约 `contract.go` + `bet_settlements` 结算扫单）。** 未包含则等 lead 推送后再开工。
> 启动前读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w06 -b feat/w06-game-kernel origin/main`。

## 目标

把 M2 最小纵切片扩成可运营的内核：回合状态机（排期→可下注→封盘→开奖→结算，含取消/作废）、桌台与限额、插件 manifest 加载骨架、1 个官方固定赔率游戏（骰宝大小单双）、注单后台查询。

## 背景文档（先读）

- `博彩平台开发文档/02_游戏插件规范与统一接口.md` v2.2：§2.1（A1 生命周期）、§2.6（能力声明）、§6.2/6.3（Round/Bet 契约）、§6.5（插件接口）
- `博彩平台开发文档/28_数据库设计总纲.md` §7.3–7.4（rounds/bets 列与状态）
- `博彩平台开发文档/24_注单后台与异常处理.md`（注单查询与异常标记口径）
- 代码：`internal/game/`（contract.go 常量/Manifest、game.go PlaceBet/SettleBet/Sweep）、`db/game/migrations/001、002`

## 所有权（只能修改）

- `internal/game/`、`db/game/`、新增 `internal/plugin/`
- 测试 schema：`game`、`public_game`（沿用），`plugin`

## 交付物

1. 回合状态机 `internal/game/round.go`：
   - `CreateRound`（1 排期）、`OpenRound`（1→2）、`LockRound`（2→3，锁盘后 PlaceBet 拒绝）、`DrawRound`（3→4 记录 result_code/result_meta）、`SettleRound`（4→5→6，对局内注单逐笔调用既有 SettleBet）、`CancelRound`（1/2/3→7 退注：解冻退款走账本 `refund:<bet_id>`，幂等）、`VoidRound`（6→8 或冲正口径按 29 号）；
   - 每次状态迁移条件更新（`WHERE status = <from>`），非法迁移返回明确错误；测试覆盖全部合法/非法迁移与取消退注。
2. 桌台与限额（迁移 `003_tables.sql`）：`game_tables`（table_id、game_id、min/max stake、status、odds 配置）；PlaceBet 增加桌台限额校验（最小改动、兼容旧调用）。
3. `internal/plugin`：manifest 文件加载（JSON → `game.Manifest` → `Validate()`）+ 注册表（game_id → manifest/配置），单测覆盖非法 manifest 拒绝加载。
4. 官方游戏 `internal/game/dice.go`：骰宝大小单双固定赔率；`Evaluate(selection, resultCode) (win bool, payout int64)` 纯函数 + 单测（含边界：豹子通杀/押大押小 1:1/单双 1:1，赔率表常量集中定义）。
5. 注单后台查询：`ListBets(ctx, tenantID, filter)`（按 round/user/status/时间游标分页）与 `GetBet`（含 bet_items），只读。
6. `SettleRound` 与既有结算扫单（`SweepUnfinishedSettlements`）兼容：回合结算失败不阻塞其他注单，扫单仍可补齐。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/game ./internal/plugin` 无输出
- `go vet ./internal/game/ ./internal/plugin/`
- `go test ./internal/game/ ./internal/plugin/ -count=1` 全绿且不 skip（既有 20+ 用例不得回归）

## 禁止

- 不改 `internal/ledger`；不实现 WASM 运行时（`internal/plugin` 只做 manifest 加载与接口占位）；不接真实 RNG 服务（用可注入的 crypto/rand 或测试桩）；不新增第三方依赖；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w06-report.md`；附回合状态机迁移总览表与官方游戏赔率表。
