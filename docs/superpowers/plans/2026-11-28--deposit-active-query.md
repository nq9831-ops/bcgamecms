# 充值主动查单（通道适配器 + 查单补偿）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 回调缺失时由主动查单兜底：定义通道适配器接口，扫描未完结充值单，逐单向通道查询权威状态，已支付走既有可重入入账/挂账/差异逻辑，失败关单，做到「以查单结果为准」（12 号 DEP-024）。

**Architecture:** `internal/deposit` 新增适配器接口与 `SweepOpenDeposits`：扫描 `deposit_orders.status IN (1,2)`（24h 宽限），按 `channel_id` 取适配器查询；`paid` 复用 `ProcessCallback`（幂等、挂账、差异池全部继承），`failed` 条件关单，其余保留待下次。`cmd/deposit` 暴露 `POST /internal/sweep-deposits` 供外部 cron 调用；真实通道实现不在本轮（先有契约再接 SDK）。

**Tech Stack:** Go 1.26（工具链 1.27.4）、pgx v5、PostgreSQL 真实库测试。

**Spec:** 设计已在会话中确认；需求依据 `博彩平台开发文档/12_充值与支付通道.md` DEP-020/024/026 与本次会话批准的方案。

## Global Constraints

- 金额整数最小单位；查询结果 `paid` 的金额为通道实收额，与订单金额不符时**必须**走既有挂账 + 差异池（不新增旁路）。
- 查单入账只经 `ProcessCallback`，不新增第二种入账路径；幂等由既有回调认领 + `deposit:<order_id>` 分录保证。
- 无适配器的通道不阻塞其他订单：计入 `errors` 继续扫描。
- 错误风格沿用 `fmt.Errorf("deposit: ...")`；不新增依赖；不改 001 迁移（无需 DDL）。
- **不要执行 git commit / git push**（主代理统一处理）。
- 仅运行 `go test ./internal/deposit/ ./cmd/deposit/ -count=1`；**禁止** `go test ./...`（与并行工作流共享 PG）。
- 环境：`export PATH="/opt/homebrew/bin:$PATH"`；测试库 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`；deposit 测试 schema 由现有 helper 管理（`deposit` / `public_deposit`）。

---

### Task 1: 适配器接口 + 扫单方法

**Files:**
- Create: `internal/deposit/channel.go`
- Create: `internal/deposit/reconcile.go`
- Test: `internal/deposit/reconcile_test.go`

**Interfaces:**
- Produces（Task 2 与外部 cron 依赖）：

```go
type ChannelOrderState int16
const (
    ChannelOrderPending  ChannelOrderState = 1
    ChannelOrderPaid     ChannelOrderState = 2
    ChannelOrderFailed   ChannelOrderState = 3
    ChannelOrderNotFound ChannelOrderState = 4
)

type QueryResult struct {
    State          ChannelOrderState
    ChannelOrderID string
    PaidMinor      int64
}

type Adapter interface {
    QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error)
}

type SweepStats struct {
    Scanned int `json:"scanned"`
    Queried int `json:"queried"`
    Paid    int `json:"paid"`
    Closed  int `json:"closed"`
    Pending int `json:"pending"`
    Errors  int `json:"errors"`
}

func (s *Store) SweepOpenDeposits(ctx context.Context, lg *ledger.Store, adapters map[string]Adapter, limit int) (SweepStats, error)
```

**实现要点：**
- 扫描：`SELECT id, tenant_id, channel_id FROM deposit_orders WHERE status IN (1,2) AND expires_at > now() - interval '24 hours' ORDER BY created_at LIMIT $1`（limit<=0 → 100）。
- 逐单：无适配器 → `Errors++`，`lastErr = fmt.Errorf("deposit: no adapter for channel %s", channelID)`，继续。
- `QueryOrder` 出错 → `Errors++`、记 lastErr、继续。
- `State == ChannelOrderPaid`：
  - `channelOrderID := result.ChannelOrderID`；为空则用 `"query:" + orderID`（合成幂等键，避免空串参与回调唯一索引）。
  - 先 `UPDATE deposit_orders SET channel_order_id = $1 WHERE id=$2 AND tenant_id=$3 AND channel_order_id IS NULL`（错误计入 Errors 并跳过该单）。
  - `err := s.ProcessCallback(ctx, lg, tenantID, channelID, channelOrderID, orderID, "paid", result.PaidMinor)`；nil → `Paid++`；err → `Errors++` 并记 lastErr（金额不符挂账也计入 errors，但订单与差异已落库）。
- `State == ChannelOrderFailed`：`UPDATE deposit_orders SET status = 6 WHERE id=$1 AND tenant_id=$2 AND status IN (1,2)`；affected>0 → `Closed++`，否则 `Pending++`。
- `Pending` / `NotFound`：`Pending++`（保持待下次查询）。
- 返回 `(stats, lastErr)`，永远继续扫完批次。

**测试（先写失败测试）** `internal/deposit/reconcile_test.go`：

```go
type stubAdapter struct {
    results map[string]QueryResult // key = orderID
    errs    map[string]error
}
func (a *stubAdapter) QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error) {
    if err := a.errs[orderID]; err != nil { return QueryResult{}, err }
    return a.results[orderID], nil
}
```

- `TestSweepPaidCreditsOrder`：`setupDepositFull(t)`；下单 1000（key-1）；`adapters{"bank_cn_01": &stubAdapter{results:{"<id>": {State: ChannelOrderPaid, ChannelOrderID: "ch-1", PaidMinor: 1000}}}}`；sweep → `Paid=1`；订单 status=4、`channel_order_id='ch-1'`、钱包 available=1000；再扫一次 → `Scanned=0`（status=4 不在扫描集）。
- `TestSweepPaidMismatchParksAndRecordsDiff`：PaidMinor=999 → 订单 7、`deposit_diffs` 一条 type=1（platform=1000/channel=999）、stats.Errors=1。
- `TestSweepFailedClosesOrder`：`ChannelOrderFailed` → 订单 6、`Closed=1`。
- `TestSweepAdapterErrorContinues`：两单，第一单 adapter 返回 error、第二单 paid → `Errors=1, Paid=1`，第二单入账。
- `TestSweepMissingAdapterCountsError`：`adapters` 为空 map → `Errors=1`，订单仍为 1。

- [ ] **Step 1: 写失败测试**（上述 5 个用例 + stub）
- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/deposit/ -run 'TestSweep' -count=1 -v`
Expected: FAIL（`SweepOpenDeposits`/常量未定义）

- [ ] **Step 3: 实现 channel.go + reconcile.go**
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/deposit/ -count=1`

---

### Task 2: HTTP 入口

**Files:**
- Modify: `cmd/deposit/main.go`
- Test: `cmd/deposit/main_test.go`

**Interfaces:**
- Consumes: Task 1 的 `SweepOpenDeposits`、`Adapter`、`SweepStats`。
- Produces: `POST /internal/sweep-deposits`（无 body 或 `{"limit":N}`），响应 `SweepStats` JSON。

**实现要点：**
- `newHandler(d *deposit.Store, lg *ledger.Store, adapters map[string]deposit.Adapter) http.Handler`；`main()` 传 `map[string]deposit.Adapter{}`（真实通道适配器接入时再注册，留空 map 即可编译可用）。
- handler 解析可选 `limit`（int，<=0 用默认），调用 sweep，500 返回错误文本，200 返回 stats。
- 现有测试的 `setupHandler` / `setupHandlerWithPool` 改为传 `map[string]deposit.Adapter{}`；新增测试自行构造 stub。

**测试（先写失败测试）：**
- `TestSweepDepositsEndpoint`：setupHandler（自带 stub 适配器 map）→ 建单 → `POST /internal/sweep-deposits` → 200，JSON `paid=1`，订单 4；重复 POST → `scanned=0`。

- [ ] **Step 1: 写失败测试**
- [ ] **Step 2: 运行确认失败**
- [ ] **Step 3: 实现路由与 handler，更新既有 setup 调用**
- [ ] **Step 4: 运行通过**

Run: `go test ./cmd/deposit/ -count=1`

---

### Task 3: 收尾自检

- [ ] `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/deposit ./cmd/deposit` 无输出
- [ ] `go vet ./internal/deposit/ ./cmd/deposit/`
- [ ] `go test ./internal/deposit/ ./cmd/deposit/ -count=1` 全绿
- [ ] 输出改动文件清单与测试用例数（不要 commit）
