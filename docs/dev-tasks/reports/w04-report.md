# W04 · 消息与通知中心完成报告

## 1. 交付清单

### 代码与迁移

| 路径 | 内容 |
|---|---|
| `internal/events/events.go` | 共享 `Event`、`Publisher` 契约及 4 个 topic 常量 |
| `internal/events/outbox.go` | `OutboxPublisher`、`Publish`、供审计期领域事务使用的 `PublishInTx` |
| `internal/notify/channel.go` | 渠道接口、站内信落库适配器、内存 email/SMS stub |
| `internal/notify/dispatcher.go` | 租约认领、订阅分发、模板渲染、重试/死信、站内信与完成标记原子提交 |
| `db/notify/migrations/001_init.sql` | `event_outbox`、`notify_templates`、`notify_subscriptions`、`inapp_messages` |
| `db/notify/migrations/002_dispatch_lease.sql` | `processing` 状态、`locked_until`/`locked_by` 租约字段及扫描索引 |

### 核心接口

```go
type Event struct {
    TenantID, Topic string
    Key             string
    Payload         []byte
    OccurredAt      time.Time
}
type Publisher interface {
    Publish(ctx context.Context, evt Event) error
}

pub := events.NewOutboxPublisher(pool)
err := pub.PublishInTx(ctx, tx, evt) // 与领域变更同一事务；发布不触发分发

dispatcher := notify.NewDispatcher(pool, map[notify.Channel]notify.Sender{
    notify.ChannelInApp: notify.NewInAppSender(pool),
    notify.ChannelEmail: notify.NewMemorySender(notify.ChannelEmail),
    notify.ChannelSMS:   notify.NewMemorySender(notify.ChannelSMS),
})
err = dispatcher.DispatchPending(100)
```

### 测试

- `internal/events/events_test.go`：4 项，覆盖幂等发布、默认时间、输入校验、事务回滚/提交、错误包装。
- `internal/notify/notify_test.go`：13 项，覆盖发布到站内信、locale 回退、缺字段退避、重试与死信、超时、并发分发、阻塞发送不占数据库锁、大整数精度、完成更新失败、租约恢复、无订阅、内存渠道与站内信回滚。
- 测试显式应用两份迁移，分别使用 `events`、`notify` 独立 schema；全部连接真实 PostgreSQL，无 `t.Skip`。

## 2. Topic 与 payload 契约表

所有 payload 必须是 JSON object。`TenantID`、`Topic`、`Key` 必填；`Key` 为业务幂等键，同一 `(tenant_id, topic, key)` 重复发布为成功 no-op。`OccurredAt` 为零值时由发布器补为 UTC 当前时间。

通知订阅事件必须包含非空字符串 `user_id`；`locale` 可选，缺省为 `en-US`。金额字段统一为整数最小单位，不使用浮点数。模板通过 `json.Decoder.UseNumber` 保留整数精度。

| Topic 常量 | topic | 建议 Key | payload 字段（类型） | 示例 |
|---|---|---|---|---|
| `events.DepositCredited` | `deposit.credited` | `deposit:<order_id>` | `user_id:string`、`order_id:string`、`amount_minor:integer`、`fee_minor:integer`、`currency:string`、`balance_minor:integer?`、`locale:string?` | `{"user_id":"u1","order_id":"d1","amount_minor":100000,"fee_minor":0,"currency":"CNY","balance_minor":200000,"locale":"zh-CN"}` |
| `events.WithdrawalSettled` | `withdrawal.settled` | `withdrawal:<withdrawal_id>` | `user_id:string`、`withdrawal_id:string`、`amount_minor:integer`、`fee_minor:integer`、`currency:string`、`status:string`、`locale:string?` | `{"user_id":"u1","withdrawal_id":"w1","amount_minor":50000,"fee_minor":1000,"currency":"CNY","status":"paid","locale":"zh-CN"}` |
| `events.KYCApproved` | `kyc.approved` | `kyc:<application_id>:approved` | `user_id:string`、`application_id:string`、`level:string?`、`locale:string?` | `{"user_id":"u1","application_id":"k1","level":"basic","locale":"en-US"}` |
| `events.BetSettled` | `bet.settled` | `bet:<bet_id>:settled` | `user_id:string`、`bet_id:string`、`round_id:string`、`stake_minor:integer`、`payout_minor:integer`、`currency:string`、`locale:string?` | `{"user_id":"u1","bet_id":"b1","round_id":"r1","stake_minor":1000,"payout_minor":2500,"currency":"CNY","locale":"zh-CN"}` |

以上领域字段为审计期接线建议契约；本窗口未修改 `deposit`、`withdraw`、`game`、`auth` 调用方。模板变量必须存在于 payload，否则 `missingkey=error` 触发失败并进入退避。

## 3. 验证证据

验证环境：Go 1.27.4，PostgreSQL `127.0.0.1:54329/bcgame_test`。最终代码提交：`2817f33`；报告提交：`e98e10e`。

```text
$ export PATH="/opt/homebrew/bin:$PATH"
$ gofmt -l ./internal/events ./internal/notify
# 无输出

$ go vet ./internal/events/ ./internal/notify/
# exit 0，无输出

$ go test ./internal/events/ ./internal/notify/ -count=1 -v
ok  bcgame/internal/events  0.281s   # 4/4 PASS
ok  bcgame/internal/notify   0.519s   # 13/13 PASS
# 无 SKIP、无 WARN/ERROR 噪声

$ go test -race ./internal/events/ ./internal/notify/ -count=1
ok  bcgame/internal/events  1.368s
ok  bcgame/internal/notify   1.665s

$ git diff --check e02eb32..HEAD
# exit 0，无输出
```

TDD 证据已保留在实施记录中：先运行新增回归测试观察到旧实现失败，再实施修复。关键 RED 包括阻塞发送仍持有事务、done 更新失败不记 attempts、大整数被舍入、耗尽租约仍发送、dead 状态缺少 `completed_at`。

## 4. 设计与取舍

1. **事务边界**：`Publish` 只写 outbox；`PublishInTx` 允许领域业务与 outbox 同事务提交。分发在事务外进行，不会因通知失败回滚资金业务。
2. **至少一次**：发布按业务键幂等；站内信按 `(tenant_id, event_id, template_code, user_id)` 唯一，并且与 outbox `done` 同事务提交。邮件/短信在供应商已接受但进程崩溃或租约过期时仍可能重发，符合至少一次语义，不宣称端到端 exactly-once。
3. **并发与锁**：认领使用 `FOR UPDATE SKIP LOCKED`，仅短事务写入 `processing` 租约后即提交；模板渲染和渠道发送不持有数据库事务。最终事务重新核对租约 token，防止过期 worker 覆盖新 worker。
4. **重试**：默认总尝试次数为 4（首次 + 3 次重试），指数退避初始 1 秒、上限 1 分钟。认领即递增 attempts；崩溃后租约过期重取也计入上限。耗尽后直接 `dead`，不再调用渠道。
5. **模板**：支持 `{{.field}}`；locale 回退为请求 locale → 主语言 → `en-US`。模板和订阅查询均按 tenant 隔离。正文按纯文本处理，不拼接 HTML。
6. **渠道**：站内信真实落库；email/SMS 仅为并发安全的内存 stub，不接真实供应商、不新增依赖。
7. **日志**：使用 `slog`，仅记录 event id、status、attempts 等元数据，不记录 payload 或 PII。

## 5. 遗留项 / 需要 lead 处理

- 审计期将 `deposit.credited`、`withdrawal.settled`、`kyc.approved`、`bet.settled` 接入各领域事务，调用 `PublishInTx` 或提交后调用 `Publish`。
- 部署时按文件名顺序应用 `001_init.sql`、`002_dispatch_lease.sql`，并启动后台 worker 周期性调用 `DispatchPending`。
- 真实 email/SMS 供应商适配器、投递回执、死信人工重放与告警平台不在本窗口范围。
- 无冻结区改动、无新增第三方依赖、未执行 `go test ./...`、未 push、未合并 `main`。

## 6. 分支与 worktree

- 分支：`feat/w04-notify`
- worktree：`/Users/hc/Documents/bcgame-w04`
- 基线：`e02eb32`
- 提交：
  - `bdf3b72 feat(notify): 实现域事件 outbox 与通知分发中心`
  - `0e6c30e fix(notify): lease dispatch claims outside delivery transactions`
  - `6afaeaf fix(notify): prevent exhausted lease reclaims`
  - `2817f33 fix(notify): finalize dead failures and quiet expected test warnings`
  - `e98e10e docs(notify): 添加 W04 交付报告与事件契约`
