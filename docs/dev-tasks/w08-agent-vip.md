# W08 · 代理佣金与 VIP 体系

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w08 -b feat/w08-agent-vip origin/main`。

## 目标

建立代理层级与佣金结算、VIP 等级与返水基础：数据模型 + 纯域计算 + 账本入账（幂等），结算触发留给审计期接线。

## 背景文档（先读）

- `博彩平台开发文档/16_代理与佣金.md`（层级、佣金计划、结算周期、防对冲口径）
- `博彩平台开发文档/25_会员等级与VIP体系.md`（等级判定、返水）
- `博彩平台开发文档/29_业务规则与领域模型总纲.md`（口径）
- 代码：`internal/ledger/`（只读）

## 所有权（只能修改）

- 新增 `internal/agent/`、`internal/vip/`、`db/agent/`、`db/vip/`
- 测试 schema：`agent`、`vip`、`public_agent`、`public_vip`

## 交付物

1. `db/agent/migrations/001_init.sql`：`agents`（user_id、parent_id、code、status）、`commission_plans`（level、rate_bp 按流水/净赢、生效期）、`commission_records`（agent_id、period、base_minor、rate_bp、amount_minor、status 1待结 2已结 3冲正、journal_no）。
2. `db/vip/migrations/001_init.sql`：`vip_tiers`（level、name、min_turnover_minor、rebate_bp、benefits jsonb）、`vip_members`（user_id、level、turnover_minor、updated_at）。
3. `internal/agent`：
   - `Bind(parentUserID, childUserID)`：建立/校验层级（禁环、层级深度上限）；
   - `ComputeCommission(ctx, agentID, period)`：按 `commission_plans` 与期间流水/净赢计算（纯函数 + 数据装配分开，便于测试）；`SettleCommission(ctx, lg, recordID)`：入账 `commission:<recordID>`（平台账户 → 代理钱包，科目沿用 ledger chart，若缺科目则申请，不自创）；
   - 幂等：同 record 重复结算恰好一次。
4. `internal/vip`：`EvaluateTier(ctx, userID, turnoverMinor)`（达标升级不降级）、`Rebate(ctx, lg, userID, stakeMinor, betID)`：按等级返水入账 `rebate:<betID>`；测试覆盖升级边界与返水幂等。
5. 测试：层级禁环/深度上限；佣金计算（流水口径、费率边界 0/10000bp）；结算重试不重复；VIP 边界等级、返水重复调用不重复入账。

## 接口契约（审计期接线用）

- 下注结算后调用 `vip.Rebate`；周期任务调用 `agent.ComputeCommission` / `SettleCommission`。本窗口不改 game/deposit。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/agent ./internal/vip` 无输出
- `go vet ./internal/agent/ ./internal/vip/`
- `go test ./internal/agent/ ./internal/vip/ -count=1` 全绿且不 skip

## 禁止

- 不改账本包；不自创科目（先查 `db/ledger` chart，缺科目写报告申请）；不新增第三方依赖；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w08-report.md`；附佣金/返水计算口径与科目使用清单。
