# W03 · 风控与反作弊基础完成报告

## 1. 分支与工作区

- 分支：`feat/w03-risk`
- Worktree：`/Users/hc/Documents/bcgame-w03`
- 基线：`origin/main` / `e02eb32fbd2d602a3b34b72d0ce592a8a80737b8`
- 状态：未提交、未合并、未 push；主工作树未改动。

## 2. 交付清单

### 数据迁移

- `db/risk/migrations/001_init.sql`
  - `risk_rules`：规则类型、场景、主体、金额阈值、次数阈值、窗口、名单值、动作、分数、启用状态。
  - `risk_events`：租户、用户、IP、设备、场景、金额、币种、事件时间。
  - `risk_decisions`：完整请求快照、分数、动作、命中规则 ID、评估时间。
  - 包含规则类型专属 NULL 约束、合法场景/动作/分数约束、租户内规则码唯一约束及评估索引。

### Go 包

- `internal/risk/types.go`：`Action`、`Request`、`Decision`、`Engine` 与请求校验。
- `internal/risk/store.go`：`Store`、可注入 `Clock`、`WithClock`、`RecordEvent`。
- `internal/risk/engine.go`：`Evaluate`、规则加载、velocity 查询、决策汇总与事务持久化。
- `internal/risk/test_helpers_test.go`：真实 PostgreSQL、独占 `risk` schema、显式迁移和测试夹具。
- `internal/risk/store_test.go`：事件写入、注入时钟、输入校验、数据库失败。
- `internal/risk/migration_test.go`：规则/事件约束和测试 schema 隔离。
- `internal/risk/engine_test.go`：四类规则正反例、滑窗、优先级、快照和无事件副作用。
- `internal/risk/concurrency_test.go`：同用户并发 Evaluate、决策失败回滚。

### 对外接口

```go
dec, err := engine.Evaluate(ctx, risk.Request{
    TenantID:   tenantID,
    UserID:     userID,
    IP:         ip,
    DeviceID:   deviceID,
    Scene:      "withdraw", // deposit / withdraw / bet
    AmountMinor: amountMinor,
    Currency:   currency,
})
```

`Action`：`1=allow`、`2=review`、`3=deny`。非 allow 动作由业务域决定拒绝或转人工；风控包不修改账本、订单或注单。

成功业务事件由调用方显式采集：

```go
err := store.RecordEvent(ctx, req)
```

## 3. 规则语义表（供 W09 展示）

| 规则类型 | 参数 | 作用范围 | 命中条件 | 命中处置 |
|---|---|---|---|---|
| `amount_limit` | `threshold_minor` | 同租户、同场景 | `request.amount_minor > threshold_minor` | 使用规则 `action`，累加 `score` |
| `velocity` | `threshold_count`、`window_seconds` | 同租户、同用户、同场景、同币种 | `occurred_at ∈ (now-window, now]` 的历史事件数 `>= threshold_count` | 使用规则 `action`，累加 `score` |
| `blacklist` | `subject_type=user/ip/device`、`match_value` | 同租户、同场景 | 请求对应字段非空且与 `match_value` 精确相等 | 使用规则 `action`，累加 `score` |
| `scene_switch` | `match_value=closed` | 同租户、同场景 | 规则启用且场景为 `closed` | 使用规则 `action`，累加 `score` |

通用规则：

- 仅 `tenant_id` 与 `scene` 都匹配且 `enabled=true` 的规则参与评估。
- 最终动作取所有命中规则中最严格者：`deny > review > allow`。
- 最终分数为命中规则分数之和，封顶 `100`；无命中时 `allow/0/[]`。
- 金额阈值是严格大于；等于阈值放行。
- velocity 只统计已由 `RecordEvent` 写入的历史事件；当前 Evaluate 请求不计入历史，未来事件不计入窗口。
- 场景重新开放时停用对应 `scene_switch` 规则；不存在关闭规则时默认允许。
- 所有时间为 UTC；`occurred_at` 当前使用服务端注入时钟。

## 4. 事务、并发与错误边界

- `Evaluate` 使用 `REPEATABLE READ` 事务，在同一快照中读取规则、velocity 历史并写入决策。
- `Evaluate` 不插入或修改 `risk_events`，避免拒绝请求污染频率，也避免与资金域事务耦合。
- 决策写入或提交失败时返回错误并回滚，不返回成功决策。
- `Store` 不保存共享可变规则/事件缓存；并发 Evaluate 仅依赖 `pgxpool` 和数据库快照。
- 请求缺少租户/用户/币种、金额非正或场景非法时，在数据库操作前拒绝。

## 5. 测试与验证证据

测试连接：`postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`，测试 helper 强制 `search_path=risk`。集成测试真实连库，不包含 skip。

| 命令 | 结果 |
|---|---|
| `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/risk` | 退出码 0，无输出 |
| `export PATH="/opt/homebrew/bin:$PATH"; go vet ./internal/risk/` | 退出码 0，无输出 |
| `export PATH="/opt/homebrew/bin:$PATH"; go test ./internal/risk/ -count=1` | `ok bcgame/internal/risk 0.528s` |
| `export PATH="/opt/homebrew/bin:$PATH"; go test -race ./internal/risk/ -count=1` | `ok bcgame/internal/risk 1.577s` |

共 19 个顶层测试；名单测试含 user/IP/device 子测试，迁移约束测试含 12 个非法规则子场景。覆盖：

- 四类规则各自命中与不命中；
- 金额等于/大于阈值；
- velocity 左开右闭、窗口滑动、未来事件排除及四维隔离；
- 禁用规则、跨租户、跨场景规则排除；
- deny/review 优先级与分数封顶；
- 请求快照、命中规则和注入时钟持久化；
- Evaluate 不新增事件；
- 同用户 24 路并发 Evaluate 在 `-race` 下通过，每请求一条决策；
- 决策写入失败回滚、上下文取消、事件数据库失败。

未运行 `go test ./...`，未测试或修改其他域包。

## 6. 偏差与设计取舍

- 未使用 `public_risk`：W03 不访问账本，无需账本只读副本。
- 未新增第三方依赖：仅使用已有 `pgx/v5` 与标准库。
- 未新增设计/计划文档：受任务所有权与冻结区约束，已确认设计记录在会话任务中。
- 首版 `RecordEvent(ctx, req)` 使用摄入时服务端时间，不接受外部事件 ID 或业务发生时间；这是骨架接口，不是生产事件总线。
- 首版 `Decision` 严格保持任务书的三字段契约，不返回决策 ID；数据库仍生成 `risk_decisions.id` 供审计查询。
- 名单使用 `risk_rules` 的精确匹配行表达，不新增独立名单管理表；白名单、灰名单、IP 段、缓存和 TTL 不在首版范围。

## 7. 遗留项 / 需要 lead 处理

### 审计期接线前置条件

1. **事件幂等与时间**：生产事件至少一次投递时，调用方必须按业务事件 ID 去重，且只在入账成功/提现完成冻结/注单接受成功后采集一次。若需回溯延迟事件，应扩展事件信封，携带 `event_id`、可信 `occurred_at`，并在租户内建立唯一约束。
2. **决策关联**：当前返回 `Action/Score/RuleIDs`，无法直接对应唯一决策行。接线前应增加请求关联键或返回 `decision_id`，供 `risk.decision.v1`、工单和审计追踪使用。
3. **输入规范化**：调用方应统一币种大小写并避免标识符首尾空白；黑名单保持精确匹配，不做静默 trim。
4. **错误分类**：当前为 `fmt.Errorf("risk: ...")` 包装错误；生产 HTTP/消息接线需区分输入错误、数据库瞬态错误和上下文取消，不能依赖错误文案匹配。

### 建议接线点（只读基线）

- 充值：`internal/deposit/callback.go` 的 `creditOrder` 在订单条件更新为已入账后采集成功事件；重试路径必须去重。
- 提现：`internal/withdraw/withdraw.go` 的 `CreateWithdrawalOrder` / `ensureFreeze` 在冻结与订单提交成功后采集申请事件。
- 投注：`internal/game/game.go` 的 `PlaceBet` / `completeClaim` 在注单本地事务提交成功后采集接受事件。
- Evaluate 的调用时序、业务失败映射和跨域补偿由 lead 在审计期决定；W03 未修改上述任何文件。

### 申请

- 无冻结区修改、无新增依赖、无跨窗口文件冲突。
- 请 lead 审核并部署 `db/risk/migrations/001_init.sql`，在审计期统一接线与上述生产契约补强。
