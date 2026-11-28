# W09 · 运营后台 / 报表 / 工单

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w09 -b feat/w09-admin origin/main`。

## 目标

搭建只读运营后台 API + 报表聚合 + 客服工单：管理员可查用户/充值/提现/注单/差异，按租户出日报表，处理工单。

## 背景文档（先读）

- `博彩平台开发文档/20_运营后台治理.md`（权限、审计日志、后台结构）
- `博彩平台开发文档/23_报表与指标字典.md`（指标口径：充值/提现/GGR/活跃）
- `博彩平台开发文档/18_客服工单与争议.md`（工单状态机与 SLA）
- 代码：`db/deposit/migrations/`、`db/withdraw/migrations/`、`db/game/migrations/`（只读表结构）、`internal/httplog`、`cmd/deposit/main.go`（handler/style 参考）

## 所有权（只能修改）

- 新增 `internal/admin/`、`internal/report/`、`internal/support/`、`cmd/admin/`、`db/report/`、`db/support/`
- 测试 schema：`adm_*` 前缀（如 `adm_report`、`adm_support`），跨域数据用 `adm_deposit`/`adm_withdraw`/`adm_game` 等副本 schema 从 `db/*/migrations` 建表种子，**不得复用他人 schema**；只读查询他域表

## 交付物

1. `cmd/admin` + `internal/admin`：
   - 鉴权：`Authorization: Bearer <token>`，token 从配置读取（单管理员 stub，不做角色体系）；
   - 只读端点：`GET /v1/admin/deposits?tenant_id=&status=&cursor=`、`GET /v1/admin/withdrawals`、`GET /v1/admin/bets`、`GET /v1/admin/diffs`（复用域 Store 的列表方法或独立只读查询）；
   - 审计日志：每个请求落 `admin_audit_logs`（操作者、路径、参数摘要、结果码），复用 httplog 风格中间件（不修改 httplog）。
2. `internal/report` + `db/report`：`DailySummary(ctx, tenantID, date)`：充值成功额/笔数、提现成功额/笔数、注单流水与 GGR（派彩−本金口径按 23 号），数据来自各域表（跨 schema 用独立只读池/限定名查询），输出结构体 + JSON 端点 `GET /v1/admin/reports/daily?tenant_id=&date=`；指标字典写入报告。
3. `internal/support` + `db/support`：工单表（ticket_no、user_id、type、status 1新建 2处理中 3已解决 4关闭、priority、messages jsonb 或子表）、创建/列表/更新状态/追加消息；`POST/GET /v1/admin/tickets`。
4. 测试：各只读端点分页与过滤；审计日志落库；日报聚合数值正确（种子数据断言）；工单状态流转合法/非法。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./cmd/admin ./internal/admin ./internal/report ./internal/support` 无输出
- `go vet ./cmd/admin/ ./internal/admin/ ./internal/report/ ./internal/support/`
- `go test ./cmd/admin/ ./internal/admin/ ./internal/report/ ./internal/support/ -count=1` 全绿且不 skip

## 禁止

- 不改任何域包与迁移；不做写操作（审核/补单等由 W05 负责，本窗口只读展示）；不新增第三方依赖；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w09-report.md`；附指标字典（指标名/公式/数据源表）与端点清单。
