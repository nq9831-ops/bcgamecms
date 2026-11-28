# W05 资金运营闭环交付报告

## 1. 交付范围

- 工作树：`/Users/hc/Documents/bcgame-w05`
- 分支：`feat/w05-money-ops`
- 基线：`e02eb32`
- 状态：实现、限定测试与静态检查完成；未 push。

本窗口完成：

1. 新增 `internal/recon` 与 `db/recon/migrations/001_init.sql`，实现通道 CSV 对账单导入、充值逐笔分类、分类查询和人工关闭。
2. 扩展 `internal/deposit/diff.go`，提供差异账龄过滤、状态汇总、长款幂等记录及事务内关闭能力。
3. 实现提现审核、打款适配器、本地 claim、账务捕获、通道查单、结算、失败退款及崩溃窗口重试。
4. 新增 `db/withdraw/migrations/002_payout.sql`，补齐打款请求/响应审计与结果状态约束。
5. 在 `cmd/deposit`、`cmd/withdraw` 接入对账、差异运营、提现审核、打款和查询 HTTP 端点。
6. 增加真实 PostgreSQL 回归测试，覆盖四类对账结果、差异账龄、提现成功/失败、未知结果、同键重试和崩溃恢复。

未修改账本包、账本迁移、配置包、CI、依赖文件或路线图；未接真实通道 SDK；未执行 `go test ./...`。

## 2. 对账单 CSV 契约

端点：`POST /v1/admin/recon/batches/import`

请求类型：`multipart/form-data`

表单字段：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `tenant_id` | 是 | 租户 ID |
| `channel_id` | 是 | 通道 ID |
| `biz_date` | 是 | 账期，格式 `YYYY-MM-DD` |
| `file` | 是 | CSV 文件，文件名进入批次记录 |

CSV 必须为 UTF-8、最多 1 MiB，头部列名、顺序和每行字段数严格匹配：

```csv
channel_order_id,merchant_order_id,amount_minor,currency,status,occurred_at,direction
```

| 列 | 约束与含义 |
| --- | --- |
| `channel_order_id` | 必填；同一文件内唯一 |
| `merchant_order_id` | 可空；平台订单 ID |
| `amount_minor` | 必填；正整数，最小货币单位 |
| `currency` | 必填；币种代码 |
| `status` | 必填；仅接受大小写不敏感的 `SUCCESS` |
| `occurred_at` | 必填；RFC3339；UTC 日期必须等于 `biz_date` |
| `direction` | 必填；W05 充值对账仅接受 `in` |

文件身份使用原始字节 SHA-256。同一 `(tenant_id, biz_date, channel_id, type=deposit)` 重复导入相同内容返回原批次；内容变化返回冲突，不产生第二份 entries 或差异。

## 3. 对账分类口径

平台有效匹配状态为 `3`（已支付）和 `4`（已入账）。通道行可通过 `channel_order_id` 或非空 `merchant_order_id` 匹配平台订单；平台订单可以跨账期按引用匹配。平台-only 扫描按 UTC 账期及 `COALESCE(paid_at, created_at)` 判定。

| 分类 | 判定 | recon entry | deposit_diffs |
| --- | --- | --- | --- |
| `matched` | 平台订单存在，金额与币种均一致 | 保存双侧引用和金额 | 不新增 |
| `platform_only` | 平台有有效支付/入账订单，本批次通道无对应行 | 保存平台引用和金额 | 不新增；保留为对账待办 |
| `amount_mismatch` | 平台订单存在，金额或币种不同 | 保存双侧引用和金额 | 不新增；回调金额不符仍沿用原 type=1 差异链路 |
| `channel_only` | 通道有成功收款，平台无有效订单 | 保存通道引用和金额 | 新增/复用 type=2 长款差异，并写入 `deposit_diff_id` |

本窗口严格保持四类，不引入第五类 `status_mismatch`。币种不同归入 `amount_mismatch`。

`channel_only` 长款差异使用 `order_id=NULL` 的部分唯一索引语义：

- `platform_minor=NULL`
- `channel_minor=通道金额`
- `diff_minor=-通道金额`
- `reason_code=RECON_CHANNEL_ONLY`
- 初始状态 `1`

相同通道单号再次出现时，仅复用金额、币种一致且状态为 `1/2` 的未关闭差异；金额/币种变化或差异已关闭均返回冲突。回调缺失订单分支与对账分支共用这一严格逻辑。

人工关闭非 `matched` entry 时，在同一事务内关闭其关联的 `deposit_diffs`；重复关闭 entry 返回错误，已关闭 diff 的幂等语义由 deposit 事务契约保证。

## 4. HTTP 接口

### deposit / recon

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/v1/admin/recon/batches/import` | 导入 CSV 并原子生成批次、entries 与长款差异 |
| `GET` | `/v1/admin/recon/entries?tenant_id=&batch_id=&match_result=&limit=` | 按租户、批次、分类查询 |
| `POST` | `/v1/admin/recon/entries/{id}/close` | 人工关闭对账 entry 及关联差异 |
| `GET` | `/internal/deposit-diffs?tenant_id=&status=&created_before=` | 差异列表；`created_before` 为 RFC3339 |
| `GET` | `/internal/deposit-diffs/stats?tenant_id=` | 按状态汇总差异数量 |

对账事务连接必须同时包含 recon 与 deposit schema。服务默认 DSN 使用 `search_path=recon,deposit`，可通过 `RECON_DATABASE_URL` 覆盖。

### withdraw

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/v1/admin/withdrawals/{id}/approve` | 审核 `1/2 → 3`，默认放行 reviewer |
| `POST` | `/v1/admin/withdrawals/{id}/payout` | 提交打款；明确失败后复用 `FailWithdrawal → 7` |
| `GET` | `/v1/admin/withdrawals/{id}/payout?tenant_id=&channel=&operator_id=` | 通道查单并推进确认/结算；未知或处理中保持状态 4 |

打款和查询端点按 `channel` 从注入的 `map[string]withdraw.PayoutAdapter` 选择适配器。未配置适配器时拒绝请求。当前主程序保持空适配器表，不接真实 SDK。

## 5. 提现状态与幂等 Saga

状态流：`1/2 → 3 → 4 → 5`；失败退款复用 `FailWithdrawal → 7`；待审拒绝为 `8`。

打款请求稳定幂等键：

```text
withdraw-payout:<withdrawal_id>:1
```

通道请求金额为 `amount_minor - fee_minor`。

### StartPayout

1. 在本地事务锁定订单。
2. 状态 3 时插入 attempt 1，并将订单更新为状态 4、写入通道；提交本地 claim。
3. 账务捕获：用户 frozen 减少，`CHANNEL_IN_TRANSIT` 增加。
4. 有通道引用时查单，否则提交打款。
5. 持久化 attempt 状态及请求/响应审计字节。
6. 未知结果返回错误并保持状态 4，不自动退款。

### ConfirmPayout

1. 状态 5 直接返回已有 attempt。
2. 非成功 attempt 向通道查单并持久化结果。
3. 处理中或未知保持状态 4。
4. 明确失败调用 `FailWithdrawal`，订单进入 7。
5. 成功执行结算分录，再条件更新订单为 5。
6. 结算已提交但状态未更新时，重试复用同一结算分录。

### 账务分录

| Journal | 语义 |
| --- | --- |
| `withdraw-capture:<id>` | frozen → channel in transit |
| `withdraw-settle:<id>` | 银行/托管结算户借记总额；通道在途贷记净额；平台收入贷记手续费 |
| `withdraw-fail:<id>` | 未捕获时 frozen → available；已捕获且通道明确失败时 transit → available |

终端 attempt 状态 `2/3` 不会被迟到的 pending/unknown 结果降级。未知或成功结果不允许自动退款；已捕获订单只有在最新 attempt 为明确失败时才允许退款。

## 6. 崩溃窗口覆盖

- 本地 `3→4 + attempt` 更新失败：回滚 claim，不捕获账务、不提交通道；重试只生成一个 attempt。
- 本地 claim 成功但账务捕获失败：订单保持 4，通道未提交；重试同键捕获并只提交一次。
- 通道已接收但响应丢失：attempt 记 unknown，订单保持 4；禁止自动退款；重试保持同一幂等键。
- 通道明确失败但退款未完成：重试保留失败 attempt，可再次调用退款并恰好恢复一次余额。
- 结算分录已提交但订单状态未落库：重试复用结算分录，不重复入账。
- 查询确认为明确失败：自动进入退款状态 7。
- 捕获前失败：直接解冻用户 frozen 到 available。

## 7. 验证证据

执行命令：

```bash
export PATH="/opt/homebrew/bin:$PATH"
gofmt -l ./internal/deposit ./internal/withdraw ./internal/recon ./cmd/deposit ./cmd/withdraw
go vet ./internal/deposit/ ./internal/withdraw/ ./internal/recon/ ./cmd/deposit/ ./cmd/withdraw/
go test ./internal/deposit/ ./internal/withdraw/ ./internal/recon/ ./cmd/deposit/ ./cmd/withdraw/ -count=1
git diff --check
```

结果：

```text
ok  	bcgame/internal/deposit	2.635s
ok  	bcgame/internal/withdraw	1.298s
ok  	bcgame/internal/recon	2.355s
ok  	bcgame/cmd/deposit	1.358s
ok  	bcgame/cmd/withdraw	0.607s
```

`gofmt -l` 无输出，`go vet`、`git diff --check` 均通过。所有资金域测试使用真实 PostgreSQL，未使用 `t.Skip`。

## 8. 提交记录

- `55a6a72 feat(recon): 补齐充值对账与差异运营`
- `703b153 fix(recon): 收紧对账匹配与长款幂等`
- `7c0bb8d fix(deposit): enforce strict callback overpayment conflicts`
- `a20e637 feat(withdraw): 实现审核打款与失败退款 Saga`
- `a5a899f feat(api): 接入对账差异与提现打款端点`
- `27a2247 fix(withdraw): 将提现手续费结算至平台收入`

## 9. 部署前置与边界

1. **账本科目前置**：冻结的 `db/ledger/migrations/001_init.sql` 未包含 `BANK_SETTLEMENT`。测试 fixture 已在测试账本 schema 中播种该科目；生产启用打款前，必须由账本所有者补充 `BANK_SETTLEMENT` 科目及相应平台账户 provisioning。本窗口遵守“不改账本包/迁移”的约束，未代为修改。
2. **认证授权**：新增 `/v1/admin/*` 端点沿用现有服务无认证层实现，生产必须经管理网关或后续认证中间件保护。
3. **通道适配器**：主程序不注册真实适配器；需在后续窗口按通道注入实现。
4. **差异范围**：W05 对账仅 `channel_only` 自动写入 type=2 差异；`platform_only` 与 `amount_mismatch` 保留为 recon entry 运营闭环，避免扩展既有充值差异状态机。
