# W03 · 风控与反作弊基础

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w03 -b feat/w03-risk origin/main`。

## 目标

建立可独立测试的风控引擎骨架：风险事件采集、规则判定（限额/频率/名单/场景开关）、决策输出（allow/review/deny + score），并定义供资金域与游戏域在审计期接线的接口。

## 背景文档（先读）

- `博彩平台开发文档/21_风控与反作弊.md`（规则分类、评分、处置动作）
- `博彩平台开发文档/29_业务规则与领域模型总纲.md`（限额与频率口径）
- 代码：`internal/deposit/`、`internal/withdraw/`、`internal/game/`（了解将被风控的调用点，只读）

## 所有权（只能修改）

- 新增 `internal/risk/`、`db/risk/`
- 测试 schema：`risk`、`public_risk`（如涉账本只读则新建独立副本）

## 交付物

1. 迁移 `db/risk/migrations/001_init.sql`：`risk_rules`（类型/阈值/窗口/动作/启用）、`risk_events`（user/ip/device/scene/amount/occurred_at）、`risk_decisions`（请求快照 + score + action + 命中规则）。
2. `internal/risk`：
   ```go
   type Action int16 // 1 allow 2 review 3 deny
   type Request struct {
       TenantID, UserID, IP, DeviceID, Scene string // scene: deposit/withdraw/bet
       AmountMinor int64
       Currency string
   }
   type Decision struct { Action Action; Score int; RuleIDs []int64 }
   type Engine interface { Evaluate(ctx context.Context, req Request) (Decision, error) }
   ```
   规则类型（首版）：金额阈值、时间窗频率（velocity，基于 risk_events）、用户/IP/设备名单、场景开关。决策落 `risk_decisions`，事件落 `risk_events`。时钟可注入（测试用 fake clock）。
3. 提供 `RecordEvent` 供调用方在上报时采集（入账成功/提现申请/下注等），Evaluate 只读历史 + 规则。
4. 测试：每条规则命中/不命中；频率窗口滑动正确；deny/review 优先级；决策持久化；并发安全（同用户并发 Evaluate）。

## 接口契约（审计期接线用）

- 调用方伪代码：`dec, err := engine.Evaluate(ctx, risk.Request{Scene: "withdraw", ...})`；`Action != allow` 由调用方决定拒绝或转人工（本窗口不写资金域代码）。
- 不在本窗口修改 deposit/withdraw/game 任何文件；接线由 lead 在审计期统一完成。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/risk` 无输出
- `go vet ./internal/risk/`
- `go test ./internal/risk/ -count=1` 全绿且不 skip

## 禁止

- 不修改其他域包与迁移；不新增第三方依赖；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w03-report.md`；附「规则语义表」（规则类型/参数/处置）供运营后台（W09）展示。
