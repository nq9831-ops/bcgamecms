# W05 · 资金运营闭环（对账 / 差异运营 / 提现打款后半段）

> **前置：main 必须已包含第 2 轮提交（主动查单 DEP-020 + 02 契约/结算扫单）。** 未包含则等 lead 推送后再开工。
> 启动前读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w05 -b feat/w05-money-ops origin/main`。

## 目标

补齐资金侧运营闭环：通道对账单导入与三方对账分类、差异池运营面（账龄/关闭）、提现审核链与打款后半段（3→4→5/6，支付通道抽象）。

## 背景文档（先读）

- `博彩平台开发文档/14_对账与差错处理.md`（REC-002/003/020/021/024：对账单、差异分类、挂账账龄）
- `博彩平台开发文档/13_提现与出款.md`（WDR-001/002、状态机 1–9、审核与打款环节）
- `博彩平台开发文档/12_充值与支付通道.md`（DEP-020/024 已有实现，读代码确认）
- 代码：`internal/deposit/`（含 `reconcile.go` 主动查单、`diff.go` 差异池）、`internal/withdraw/`、`cmd/deposit/`、`cmd/withdraw/`

## 所有权（只能修改）

- `internal/deposit/`、`internal/withdraw/`、`cmd/deposit/`、`cmd/withdraw/`、新增 `internal/recon/`、`db/recon/`、`db/withdraw/`（新迁移）
- 测试 schema：沿用 `deposit`/`public_deposit`/`withdraw`/`public_withdraw`/`deposit_cmd`/`withdraw_cmd`，新增 `recon`/`public_recon`

## 交付物

1. 对账（`internal/recon` + `db/recon/migrations/001_init.sql`）：
   - `recon_batches`（通道/账期/文件摘要/状态）、`recon_entries`（通道单号/金额/方向/匹配结果）；
   - CSV 导入器（通道对账单 stub 格式，写明列定义）→ 与 `deposit_orders`（充值）逐笔匹配：匹配成功标记；平台有单通道无 → 分类；金额不符 → 分类；通道有单平台无 → 分类并触发长款差异（写 `deposit_diffs` type=2，经 deposit 导出方法或 SQL 契约）；
   - 分类结果查询接口（按批次/类型），差异可人工关闭（联动 `deposit_diffs` 状态）。
2. 差异运营面（`internal/deposit/diff.go` 扩展）：账龄查询（`ListDiffs` 增 `created_before`/`age` 过滤或新方法）、按状态汇总统计。
3. 提现后半段（`internal/withdraw`）：
   - 审核：`ApproveWithdrawal`（1/2 → 3），可选校验钩子（KYC 等级由接口注入，本窗口先定义 `Reviewer` 接口 + 默认放行实现）；
   - 打款：`PayoutAdapter` 接口（提交出款/查单）+ `StartPayout`（3→4）、`ConfirmPayout`（4→5）、失败复用 `FailWithdrawal`（→7）；
   - 迁移 `db/withdraw/migrations/002_payout.sql`（`payout_attempts` 已有则复用/补列，先查 28 号）；
   - `cmd/withdraw` 增审核/打款/查询端点。
4. 测试：对账分类四类用例；差异账龄过滤；提现审核→打款→成功/失败流程（fake adapter）；打款崩溃窗口（3→4 落库失败重试）恰好一次。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/deposit ./internal/withdraw ./internal/recon ./cmd/deposit ./cmd/withdraw` 无输出
- `go vet ./internal/deposit/ ./internal/withdraw/ ./internal/recon/ ./cmd/deposit/ ./cmd/withdraw/`
- `go test ./internal/deposit/ ./internal/withdraw/ ./internal/recon/ ./cmd/deposit/ ./cmd/withdraw/ -count=1` 全绿且不 skip

## 禁止

- 不改账本包（分录仍走 `internal/ledger` 既有 API）；不接真实通道 SDK；不新增第三方依赖（CSV 用 encoding/csv）；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w05-report.md`；附对账单 CSV 列定义与差异分类口径表。
