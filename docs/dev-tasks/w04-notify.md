# W04 · 消息与通知中心

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w04 -b feat/w04-notify origin/main`。

## 目标

建立域事件发布 + 站内信/邮件/短信通知中心：outbox 事务外投递（至少一次）、订阅分发、模板渲染、渠道适配器（站内信落库，邮件/短信先 stub）。

## 背景文档（先读）

- `博彩平台开发文档/17_消息与通知中心.md`（模板、渠道、订阅、重试与死信）
- `博彩平台开发文档/19_内容管理与国际化.md`（文案模板与 i18n 关联，只取模板约定）
- 代码：`internal/deposit/callback.go`、`internal/withdraw/withdraw.go`（未来事件源，只读）；`internal/uitl` 无——日志统一 `slog`，参照 `internal/httplog`

## 所有权（只能修改）

- 新增 `internal/events/`、`internal/notify/`、`db/notify/`
- 测试 schema：`notify`、`events`

## 交付物

1. `internal/events`（共享契约，其他窗口只 import 不改）：
   ```go
   type Event struct { TenantID, Topic string; Key string; Payload []byte; OccurredAt time.Time }
   type Publisher interface { Publish(ctx context.Context, evt Event) error }
   ```
   实现基于 `db/notify` 的 outbox 表（`event_outbox`：id、topic、payload、status、attempts、next_retry_at）；至少一次语义 + 指数退避 + 上限转 dead。
2. `internal/notify`：模板表（`notify_templates`：code、locale、channel、subject、body，支持 `{{.field}}` 占位）、订阅注册（topic → 模板 code + 渠道）、分发器 `DispatchPending(limit)`（拉取 outbox → 渲染 → 渠道发送 → 标记）；站内信表 `inapp_messages`；email/sms 渠道为接口 + 内存 stub（不接真实供应商）。
3. 测试：Publish→Dispatch→站内信一条且 outbox done；模板缺字段报错并退避；失败重试 attempts 增长、超限 dead；重复 Dispatch 不重复发送（状态机 + 行锁）。

## 接口契约（审计期接线用）

- 资金域/游戏域在审计期调用 `events.Publish` 发布 `deposit.credited`、`withdrawal.settled`、`kyc.approved`、`bet.settled` 等 topic（本窗口只定义 topic 常量与示例 payload 文档，不改调用方）。
- 不在本窗口修改 deposit/withdraw/game/auth 任何文件。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/events ./internal/notify` 无输出
- `go vet ./internal/events/ ./internal/notify/`
- `go test ./internal/events/ ./internal/notify/ -count=1` 全绿且不 skip

## 禁止

- 不接真实邮件/短信供应商；不新增第三方依赖；不改其他域包；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w04-report.md`；附「topic 与 payload 契约表」。
