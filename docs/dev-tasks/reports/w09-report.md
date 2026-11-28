# W09 完成报告：运营后台 / 日报 / 客服工单

## 1. 交付清单

### 统一入口与只读后台

- `cmd/admin/main.go`：读取 `SERVICE_CONFIG`，严格校验 version、本地监听地址、管理员 token 与 schema；初始化连接池，并通过 `admin.NewHandler` 组装鉴权、审计、报表和工单路由。token 仅从配置读取，不从环境变量读取。
- `internal/admin/types.go`：只读列表响应类型与配置。
- `internal/admin/store.go`：限定 schema 的只读 Store 与统一 handler 装配；用户查询仅投影非敏感字段。
- `internal/admin/list.go`：充值、提现、注单、差异与用户列表；统一 `tenant_id`、`status`、`limit`、`cursor` 校验及游标分页。
- `internal/admin/auth.go`：严格 Bearer 鉴权，常量时间 token 比较，actor 写入请求上下文。
- `internal/admin/audit.go`：每个请求（含 401）同步落审计；审计失败时返回 500，不泄露业务响应。查询参数按白名单与值格式过滤，游标仅记录 `[redacted]`；请求体仅提取白名单字段，响应缓冲区上限 4 MiB，不记录工单正文、主题或描述。
- `db/report/migrations/001_admin_audit_logs.sql`：`admin_audit_logs` 表及时间、actor、method/path、status 索引。

公开接口：

```go
admin.NewStore(pool *pgxpool.Pool, cfg admin.Config) (*admin.Store, error)
admin.Authenticate(token, actor string, next http.Handler) http.Handler
(*admin.Store).NewHandler(token, actor string, extra ...func(*http.ServeMux)) http.Handler
```

### 日报与指标字典

- `internal/report/report.go`：UTC 自然日聚合、可选币种过滤、指标字典查询和 JSON 端点。
- `db/report/migrations/002_metric_definitions.sql`：9 项指标定义。
- 公开接口：

```go
report.NewStore(pool *pgxpool.Pool, cfg report.Config) (*report.Store, error)
(*report.Store).DailySummary(ctx context.Context, tenantID string, date time.Time) (report.DailySummary, error)
(*report.Store).DailySummaryByCurrency(ctx context.Context, tenantID string, date time.Time, currency string) (report.DailySummary, error)
(*report.Store).Metrics(ctx context.Context) ([]report.MetricDefinition, error)
(*report.Store).RegisterRoutes(mux *http.ServeMux)
```

### 客服工单

- `internal/support/support.go`：工单创建、列表、详情、状态更新、消息追加及严格 1–4 状态流转；详情消息支持有界游标分页。
- `db/support/migrations/001_tickets.sql`：`tickets`、`ticket_messages` 表及列表/消息索引。
- 公开接口：

```go
support.NewStore(pool *pgxpool.Pool, schema string) (*support.Store, error)
(*support.Store).RegisterRoutes(mux *http.ServeMux)
```

状态机：`1 → 2/3/4`、`2 → 3/4`、`3 → 2/4`；同状态和关闭状态后的更新均返回 409。状态更新与消息追加使用行锁；工单详情使用只读 `REPEATABLE READ` 事务保证一致快照。

### 测试

所有集成测试均连接真实 PostgreSQL，按显式迁移文件建表，使用独占 `adm_*` schema，未使用 skip。

- `cmd/admin/main_test.go`：`TestLoadConfigDefaults`、`TestLoadConfigExplicitValuesAndEnvironmentOverrides`、`TestLoadConfigRejectsInvalidInput`、`TestLoadConfigAcceptsPortBoundaries`、`TestLoadConfigTokenEnvironmentIsNotUsed`、`TestNewHandlerErrors`。
- `cmd/admin/integration_test.go`：`TestAdminCommandIntegration`，覆盖 401、四个只读端点、日报、指标、工单创建/列表及全部请求审计。
- `internal/admin/admin_test.go`：`TestUsersPaginationFilteringAndPrivacy`、`TestDepositsPaginationAndFiltering`、`TestWithdrawalsPaginationAndFiltering`、`TestBetsPaginationAndFiltering`、`TestDiffsPaginationAndFiltering`、`TestListValidation`、`TestAuthenticateStrictBearer`、`TestAuditLogsAuthenticatedAndUnauthenticatedRequests`、`TestNewHandlerRequiresAuthenticationForAllRoutes`、`TestAuditAllowsLargeValidResponse`、`TestAuditIncludesSafeMutationParameters`、`TestAuditQuerySummaryWhitelistsAndRedacts`、`TestAuditRejectsOversizedResponse`、`TestAuditWriteFailureReturnsInternalServerError`、`TestParamsSummaryIsBoundedAndValidJSON`、`TestCursorRejectsYearZero`、`TestNewStoreValidatesSchemaIdentifiers`。
- `internal/report/report_test.go`：`TestDailySummaryRejectsMixedCurrenciesWithoutFilter`、`TestDailySummaryByCurrencyFiltersAllDomains`、`TestDailySummaryReportsSoleCurrency`、`TestDailySummaryEmptyAndUTCInput`、`TestNewStoreRejectsInvalidSchemas`、`TestDailySummaryHTTPValidationAndSuccess`、`TestDailySummaryHTTPQueryErrorReturns500`、`TestMetricsReturnsNineDefinitions`、`TestMetricsHTTP`。
- `internal/support/support_test.go`：`TestNewStoreValidatesSchema`、`TestCreateTicketDefaultsAndValidation`、`TestListPaginationAndFiltering`、`TestDetailAndMessages`、`TestDetailMessagesPaginate`、`TestStateMachineAndTimestamps`、`TestClosedTicketRejectsMessages`、`TestNotFoundAndMethodErrors`、`TestRequestFieldLimits`、`TestDatabaseErrorDoesNotExposeDetails`、`TestMigrationIndexesUnfilteredList`、`TestAppendMessageTimestampAfterLockWait`、`TestMigrationSchemaAndCursorValidation`、`TestGetTicketUsesReadOnlyRepeatableReadTransaction`、`TestConcurrentTransitionsSerialize`。

测试 schema：`adm_admin_deposit`、`adm_admin_withdraw`、`adm_admin_game`、`adm_admin_auth`、`adm_admin_report`、`adm_report_deposit`、`adm_report_withdraw`、`adm_report_game`、`adm_report_metrics`、`adm_support`、`adm_cmd_deposit`、`adm_cmd_withdraw`、`adm_cmd_game`、`adm_cmd_auth`、`adm_cmd_report`、`adm_cmd_support`。

## 2. 端点清单

所有端点均要求 `Authorization: Bearer <token>`，并同步写审计日志。

| 方法 | 路径 | 参数 / 说明 |
|---|---|---|
| GET | `/v1/admin/deposits` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor` |
| GET | `/v1/admin/withdrawals` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor` |
| GET | `/v1/admin/bets` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor`；按 `placed_at` 分页 |
| GET | `/v1/admin/diffs` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor` |
| GET | `/v1/admin/users` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor`；不返回手机号、邮箱、凭证字段 |
| GET | `/v1/admin/reports/daily` | 必填 `tenant_id`、`date=YYYY-MM-DD`；可选 `currency`；多币种必须显式指定币种 |
| GET | `/v1/admin/metrics` | 返回按 code 排序的指标字典 |
| POST | `/v1/admin/tickets` | 创建工单；必填 `tenant_id`、`user_id`、`type`、`subject`、`description` |
| GET | `/v1/admin/tickets` | 必填 `tenant_id`；可选 `status`、`limit`、`cursor` |
| GET | `/v1/admin/tickets/{id}` | 工单详情及消息；可选 `message_limit=1..200`（默认 200）、`message_cursor` |
| PATCH | `/v1/admin/tickets/{id}` | `{"status":1..4}`，校验状态机 |
| POST | `/v1/admin/tickets/{id}/messages` | 追加消息；关闭工单返回 409 |

列表统一返回 `{"items":[],"next_cursor":""}`；默认 `limit=50`，范围 `1..200`；游标采用 `created_at DESC, id DESC` 键集分页（注单为 `placed_at DESC, id DESC`），载荷为 base64url JSON。工单详情消息按 `id ASC` 顺序分页（游标为上一页最大 id），响应通过 `next_message_cursor` 返回下一页游标。

## 3. 指标字典

日报按 UTC 半开区间 `[当日 00:00:00, 次日 00:00:00)` 聚合；金额均为整数最小单位。未传 `currency` 时，仅允许零种或单种成功业务币种；检测到多币种返回 400，要求调用方显式传币种，避免无汇率折算的跨币种相加。

| 指标名 | 公式 | 数据源表 | 口径 |
|---|---|---|---|
| 充值额 `deposit_amount` | `SUM(credited_minor)` | `deposit_orders` | `status=4`，按 `credited_at` 归日 |
| 充值笔数 `deposit_count` | `COUNT(*)` | `deposit_orders` | `status=4`，按 `credited_at` 归日 |
| 提现额 `withdrawal_amount` | `SUM(amount_minor)` | `withdrawal_orders` | `status=5`，按 `paid_at` 归日；不扣手续费 |
| 提现笔数 `withdrawal_count` | `COUNT(*)` | `withdrawal_orders` | `status=5`，按 `paid_at` 归日 |
| 投注额 `stake_amount` | `SUM(total_stake_minor)` | `bets` | `status IN (2,4)`，按 `placed_at` 归日；含未结算 |
| 已结算投注额 `settled_stake_amount` | `SUM(total_stake_minor)` | `bets` | `status=4`，按 `settled_at` 归日 |
| 派彩 `payout_amount` | `SUM(COALESCE(total_payout_minor,0))` | `bets` | `status=4`，按 `settled_at` 归日；含本金 |
| 账务 GGR `ggr` | `settled_stake_amount - payout_amount` | `bets` | 按 23 号文档，派彩含本金，允许为负，不含优惠成本 |
| 净充值 `net_deposit` | `deposit_amount - withdrawal_amount` | `deposit_orders`、`withdrawal_orders` | 同一日报与币种口径 |

## 4. 验证证据

执行目录：`/Users/hc/Documents/bcgame-w09`。

```text
$ export PATH="/opt/homebrew/bin:$PATH"
$ gofmt -l ./cmd/admin ./internal/admin ./internal/report ./internal/support
（无输出）
$ go vet ./cmd/admin/ ./internal/admin/ ./internal/report/ ./internal/support/
（退出码 0，无输出）
$ go test ./cmd/admin/ ./internal/admin/ ./internal/report/ ./internal/support/ -count=1
ok  	bcgame/cmd/admin	0.436s
ok  	bcgame/internal/admin	1.433s
ok  	bcgame/internal/report	0.729s
ok  	bcgame/internal/support	0.502s
```

- 48 个顶层测试全部通过；测试源中无 `t.Skip` / `SkipNow`。
- 首次验收命令误在主工作区执行，因目标目录不存在而退出；未修改任何文件，随后在 W09 worktree 重跑通过。
- 未运行 `go test ./...`，未 push。

## 5. 偏差与设计取舍

- 域包没有可直接复用的列表 API，因此按任务允许的“独立只读查询”实现限定 schema 查询；未修改任何域包或域迁移。
- 任务书 GGR 描述中的“派彩−本金”措辞与 23 号文档正文不一致；以 23 号文档为准，采用 `总注额 − 总派彩`，派彩含本金，并用负 GGR 种子测试锁定口径。
- 工单按任务要求采用简化 1–4 状态机，未实现 18 号文档中的完整争议/SLA 流程。
- 单管理员 actor 来自配置，不实现 RBAC；token 只从 `SERVICE_CONFIG` 读取，数据库 URL/schema 可用环境变量覆盖。
- 审计采用同步写库并 fail closed；当审计表不可写时请求返回 500，避免出现无审计的业务成功响应。
- 审计请求体最多读取 64 KiB，仅提取 `tenant_id`、`user_id`、`type`、`status`、`sender_type`、`sender_id`、`is_internal` 白名单字段；查询参数同样按白名单与值格式过滤，`cursor` / `message_cursor` 只记录 `[redacted]`，摘要长度均有限制，不记录消息正文、主题、描述、凭证或 PII。
- 报表支持可选 `currency` 过滤；未传币种时若同一租户同一 UTC 日存在多种成功业务币种，拒绝汇总并返回 400，不进行汇率折算。
- 审计写库与工单事务不在同一数据库事务中：审计表故障时客户端收到 500，但已提交的工单写入不会回滚。该故障窗口需要运维监控和人工对账，不能将当前实现视为跨表原子审计。

## 6. 遗留项 / 需要 lead 处理的申请

- 无冻结区修改、无新增第三方依赖、无跨窗口文件改动。
- 审计表与工单表跨 schema、无外键且未使用分布式事务；lead 在上线前应评估审计写失败时的告警、补偿与人工核账流程。
- lead 合并后需为 `db/report`、`db/support` 应用迁移，并在生产配置中注入管理员 token、数据库连接与各域 schema。
- 本窗口仅实现服务端 API；前台页面、网关转发、生产密钥托管与完整 RBAC 不在 W09 范围。

## 7. 分支与 worktree

- 分支：`feat/w09-admin`
- 基线：`e02eb32`
- worktree：`/Users/hc/Documents/bcgame-w09`
