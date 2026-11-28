# 充值差错闭环（差异池 + 双人复核补单）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 回调金额不符 / 长款（平台无单）/ 状态不符回调落差异池；运营可申请补单，第二位运营复核批准后经账本 `SUSPENSE → 用户钱包` 调整入账，全程可查。

**Architecture:** deposit schema 追加 `deposit_diffs`（只追加，对齐 14 号 REC-020/021/024）；回调侧在既有挂账逻辑上补写差异；人工补单走独立调整分录（journal `manual-deposit:<diff_id>`，幂等），diff 状态机 1待处理 → 2待复核 → 3已关闭。

**Tech Stack:** Go 1.26（工具链 1.27.4）、pgx v5、PostgreSQL（真实库集成测试）、`golang.org/x/crypto` 不新增依赖。

**Spec:** 设计已在会话中批准；需求依据 `博彩平台开发文档/12_充值与支付通道.md`（DEP-021/023/025/026）与 `博彩平台开发文档/14_对账与差错处理.md`（REC-020/021/023/024）。

## Global Constraints

- 金额一律整数最小单位（minor）；时间 UTC；不得改动既有账本规则（借贷平衡/余额非负触发器）。
- 差异表只追加，不覆盖历史；同 `(tenant_id, order_id, type)` 只保留一条，重复回调不得重复落差异。
- 补单必须双人复核：`submitted_by` 与 `approved_by` 不得为同一 `operator_id`（DEP-025）。
- 补单入账只入一次：账本 journal 幂等号 `manual-deposit:<diff_id>`。
- 本项目尚无鉴权层：operator 身份由请求体 `operator_id` 提供，与仓库现状一致。
- 错误风格沿用 `fmt.Errorf("deposit: ...")` / `errors.New("deposit: ...")`。
- **不要执行 git commit**（由主代理统一审查后提交）。
- 仅运行本工作流相关测试：`go test ./internal/deposit/ ./cmd/deposit/ -count=1`；不要跑 `go test ./...`（与并行工作流共享 PG，避免 schema 冲突）。
- 环境：`export PATH="/opt/homebrew/bin:$PATH"`；测试库 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`。

---

### Task 1: 差异表迁移 + 测试接线

**Files:**
- Create: `db/deposit/migrations/002_diffs.sql`
- Modify: `internal/deposit/callback_test.go`（setupDepositFull 的迁移应用列表）
- Modify: `internal/deposit/order_test.go`（setupDeposit 的迁移应用列表）
- Modify: `cmd/deposit/main_test.go`（setupHandlerWithPool 的迁移应用列表）

**Interfaces:**
- Produces: 表 `deposit_diffs`（列见下），后续所有任务依赖。

- [ ] **Step 1: 写迁移**

```sql
-- 002_diffs.sql — 充值差异池（对齐 14 号 REC-020/021/024；只追加）
-- diff_minor = COALESCE(platform_minor,0) - COALESCE(channel_minor,0)
-- 正=短款（平台应收 > 通道实收），负=长款（通道多出）。
BEGIN;

CREATE TABLE deposit_diffs (
  id                bigserial PRIMARY KEY,
  tenant_id         text NOT NULL,
  type              smallint NOT NULL,      -- 1金额不符 2长款(平台无单) 3状态不符
  order_id          text,
  user_id           text,
  channel_id        text,
  channel_order_id  text,
  platform_minor    bigint,
  channel_minor     bigint,
  diff_minor        bigint NOT NULL DEFAULT 0,
  currency          text,
  status            smallint NOT NULL DEFAULT 1, -- 1待处理 2待复核 3已关闭
  reason_code       text,
  resolution        text,
  submitted_by      text,
  approved_by       text,
  created_at        timestamptz NOT NULL DEFAULT now(),
  resolved_at       timestamptz
);
CREATE UNIQUE INDEX uq_deposit_diff_order
  ON deposit_diffs (tenant_id, order_id, type) WHERE order_id IS NOT NULL;
CREATE UNIQUE INDEX uq_deposit_diff_channel
  ON deposit_diffs (tenant_id, channel_id, channel_order_id, type)
  WHERE order_id IS NULL AND channel_order_id IS NOT NULL;
CREATE INDEX idx_deposit_diff_status ON deposit_diffs (status, created_at);

COMMIT;
```

- [ ] **Step 2: 测试接线**：把现有各 setup 里对 `001_init.sql` 的应用改为依次应用 `001_init.sql`、`002_diffs.sql`（参照 `internal/auth/auth_test.go:37` 的列表写法）。

- [ ] **Step 3: 跑现有测试确认不回归**

Run: `go test ./internal/deposit/ ./cmd/deposit/ -count=1`
Expected: PASS

---

### Task 2: 差异写入 + 列表（服务层）

**Files:**
- Create: `internal/deposit/diff.go`
- Test: `internal/deposit/diff_test.go`

**Interfaces:**
- Consumes: `deposit_diffs` 表。
- Produces（Task 3/4 依赖）：

```go
const (
    DiffTypeAmountMismatch int16 = 1
    DiffTypeOverpayment    int16 = 2
    DiffTypeStatusMismatch int16 = 3

    DiffStatusPending   int16 = 1
    DiffStatusRequested int16 = 2
    DiffStatusClosed    int16 = 3
)

type Diff struct {
    ID int64
    TenantID string
    Type int16
    OrderID, UserID, ChannelID, ChannelOrderID *string
    PlatformMinor, ChannelMinor *int64
    DiffMinor int64
    Currency *string
    Status int16
    ReasonCode, Resolution, SubmittedBy, ApprovedBy *string
    CreatedAt time.Time
    ResolvedAt *time.Time
}

type diffInsert struct {
    TenantID string
    Type int16
    OrderID, UserID, ChannelID, ChannelOrderID *string
    PlatformMinor, ChannelMinor *int64
    Currency *string
}

func (s *Store) recordDiff(ctx context.Context, d diffInsert) error
func (s *Store) ListDiffs(ctx context.Context, tenantID string, status int16, limit int) ([]Diff, error)
```

- [ ] **Step 1: 先写失败测试** `internal/deposit/diff_test.go`

```go
func TestRecordDiffDeduplicates(t *testing.T) {
    s, _ := setupDepositFull(t)
    ctx := context.Background()
    oid := "ord-1"
    for i := 0; i < 2; i++ {
        if err := s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeAmountMismatch, OrderID: &oid}); err != nil {
            t.Fatalf("recordDiff: %v", err)
        }
    }
    var n int
    if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs WHERE order_id = 'ord-1'`).Scan(&n); err != nil {
        t.Fatalf("count: %v", err)
    }
    if n != 1 {
        t.Fatalf("diffs = %d, want 1 (dedupe)", n)
    }
}

func TestListDiffs(t *testing.T) {
    s, _ := setupDepositFull(t)
    ctx := context.Background()
    oid1, oid2 := "ord-1", "ord-2"
    _ = s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeAmountMismatch, OrderID: &oid1})
    _ = s.recordDiff(ctx, diffInsert{TenantID: "t1", Type: DiffTypeOverpayment, OrderID: &oid2})
    diffs, err := s.ListDiffs(ctx, "t1", 0, 10)
    if err != nil || len(diffs) != 2 {
        t.Fatalf("ListDiffs = %d, %v; want 2, nil", len(diffs), err)
    }
    pending, err := s.ListDiffs(ctx, "t1", DiffStatusPending, 10)
    if err != nil || len(pending) != 2 {
        t.Fatalf("pending = %d, %v; want 2", len(pending), err)
    }
}
```

- [ ] **Step 2: 运行确认失败**（recordDiff 未定义）
- [ ] **Step 3: 实现 diff.go**
  - `recordDiff`：`INSERT ... ON CONFLICT DO NOTHING`，`diff_minor = COALESCE(platform,0)-COALESCE(channel,0)` 在 Go 侧计算。
  - `ListDiffs`：`status=0` 查全部；`ORDER BY id DESC LIMIT $3`；扫描时用 `pgtype`/指针扫描可空列（nullable 用 `*string`/`*int64`，pgx 支持）。
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/deposit/ -run 'TestRecordDiff|TestListDiffs' -count=1 -v`

---

### Task 3: 回调侧落差异（金额不符 / 长款 / 状态不符）

**Files:**
- Modify: `internal/deposit/callback.go`
- Test: `internal/deposit/callback_test.go`（新增断言，既有挂账用例保留）

**Interfaces:**
- Consumes: Task 2 的 `recordDiff`、常量。
- Produces: 回调三个异常分支自动落差异（幂等）。

- [ ] **Step 1: 写失败测试**

```go
func TestAmountMismatchRecordsDiff(t *testing.T) {
    s, lg := setupDepositFull(t)
    ctx := context.Background()
    orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
    _ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999)
    _ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999) // redelivery
    var typ, status int16
    var platform, channel, diff int64
    if err := s.pool.QueryRow(ctx, `SELECT type, status, platform_minor, channel_minor, diff_minor FROM deposit_diffs WHERE order_id = $1`, orderID).
        Scan(&typ, &status, &platform, &channel, &diff); err != nil {
        t.Fatalf("query diff: %v", err)
    }
    if typ != 1 || status != 1 || platform != 1000 || channel != 999 || diff != 1 {
        t.Fatalf("diff = %d/%d/%d/%d/%d, want 1/1/1000/999/1", typ, status, platform, channel, diff)
    }
    var n int
    _ = s.pool.QueryRow(ctx, `SELECT count(*) FROM deposit_diffs`).Scan(&n)
    if n != 1 {
        t.Fatalf("diffs = %d, want 1", n)
    }
}

func TestUnknownOrderRecordsOverpaymentDiff(t *testing.T) {
    s, lg := setupDepositFull(t)
    ctx := context.Background()
    if err := s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-x", "missing-order", "paid", 500); err == nil {
        t.Fatal("unknown order must error")
    }
    var typ int16
    var diff int64
    if err := s.pool.QueryRow(ctx, `SELECT type, diff_minor FROM deposit_diffs WHERE order_id = 'missing-order'`).Scan(&typ, &diff); err != nil {
        t.Fatalf("query diff: %v", err)
    }
    if typ != 2 || diff != -500 {
        t.Fatalf("diff = %d/%d, want type 2 / -500 (长款)", typ, diff)
    }
}
```

- [ ] **Step 2: 运行确认失败**
- [ ] **Step 3: 实现**
  - 金额不符分支：`parkOrder` 后 `recordDiff`（Type=1，带 platform=订单额、channel=回调额、currency、order/user/channel 引用）。recordDiff 失败时把错误并入返回值。
  - `pgx.ErrNoRows` 分支：`recordDiff`（Type=2，OrderID=回调声明的 orderID，channel_minor=回调额；平台侧 nil）。
  - status 5/6 挂账分支：`recordDiff`（Type=3，platform=订单额、channel=回调额）。
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/deposit/ -count=1`

---

### Task 4: 双人复核补单 + 拒绝关闭（服务层）

**Files:**
- Modify: `internal/deposit/diff.go`
- Test: `internal/deposit/diff_test.go`

**Interfaces:**
- Produces:

```go
// RequestManualCredit: 1 → 2，记录 submitted_by/reason_code。
func (s *Store) RequestManualCredit(ctx context.Context, tenantID string, diffID int64, operatorID, reason string) error
// ApproveManualCredit: 2 → 3，复核通过并从 SUSPENSE 入账用户钱包（幂等）。
func (s *Store) ApproveManualCredit(ctx context.Context, lg *ledger.Store, tenantID string, diffID int64, operatorID, note string) error
// RejectDiff: 1/2 → 3；若关联订单处于挂账 7，则关闭为 6。
func (s *Store) RejectDiff(ctx context.Context, tenantID string, diffID int64, operatorID, reason string) error
```

- [ ] **Step 1: 写失败测试**（真实 PG；复用 `setupDepositFull` 与 `seed` 方式——diff 测试需自行建 order + 余额）：

```go
func TestManualCreditDualReview(t *testing.T) {
    s, lg := setupDepositFull(t)
    ctx := context.Background()
    // 造一个金额不符挂账单
    orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
    _ = s.ProcessCallback(ctx, lg, "t1", "ch1", "ch-order-1", orderID, "paid", 999)
    var diffID int64
    _ = s.pool.QueryRow(ctx, `SELECT id FROM deposit_diffs WHERE order_id = $1`, orderID).Scan(&diffID)

    // 未申请不能批准
    if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op2", "ok"); err == nil {
        t.Fatal("approve before request must fail")
    }
    if err := s.RequestManualCredit(ctx, "t1", diffID, "op1", "通道流水核对一致"); err != nil {
        t.Fatalf("request: %v", err)
    }
    // 同人复核被拒
    if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op1", "self"); err == nil {
        t.Fatal("same operator approve must fail")
    }
    if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op2", "双人复核通过"); err != nil {
        t.Fatalf("approve: %v", err)
    }
    // 钱包入账 1000（fee=0），订单 7→4，差异关闭
    walletID, _ := lg.CreateAccount(ctx, "t1", "u1", "CNY")
    av, _, _, _, _ := lg.GetBalance(ctx, walletID)
    if av != 1000 {
        t.Fatalf("available = %d, want 1000", av)
    }
    var orderStatus, diffStatus int16
    _ = s.pool.QueryRow(ctx, `SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&orderStatus)
    _ = s.pool.QueryRow(ctx, `SELECT status FROM deposit_diffs WHERE id = $1`, diffID).Scan(&diffStatus)
    if orderStatus != 4 || diffStatus != 3 {
        t.Fatalf("order/diff = %d/%d, want 4/3", orderStatus, diffStatus)
    }
    // 重复批准：拒绝且不重复入账
    if err := s.ApproveManualCredit(ctx, lg, "t1", diffID, "op3", "again"); err == nil {
        t.Fatal("second approve must fail")
    }
    av2, _, _, _, _ := lg.GetBalance(ctx, walletID)
    if av2 != 1000 {
        t.Fatalf("available after second approve = %d, want 1000", av2)
    }
}

func TestRejectDiffClosesParkedOrder(t *testing.T) { /* 上述挂账单 → RejectDiff(op1) → diff 3，order 6，余额 0 */ }
func TestOverpaymentDiffCannotBeCredited(t *testing.T) { /* type=2 的 diff：request 后 approve → error（无关联订单可入账） */ }
```

- [ ] **Step 2: 运行确认失败**
- [ ] **Step 3: 实现**
  - `RequestManualCredit`：`UPDATE ... SET status=2, submitted_by=$2, reason_code=$3 WHERE id AND tenant AND status=1`；0 行 → 明确错误。
  - `ApproveManualCredit`：
    1. tx + `SELECT ... FOR UPDATE`；校验 status=2、`submitted_by <> operatorID`、order_id 非空；
    2. 读订单：存在且 `status=7`；`credit = amount_minor - fee_minor`；
    3. `CreateAccount` + `EnsurePlatformAccount(tenant, "SUSPENSE", currency)`；
    4. `Post` journal `manual-deposit:<diffID>`：`{SUSPENSE, bucket1, D, credit}` + `{wallet, bucket1, C, credit}`；
    5. `UPDATE deposit_orders SET status=4, credited_minor=credit, credited_at=now() WHERE id AND status=7`；
    6. `UPDATE deposit_diffs SET status=3, resolution=$note, approved_by=$op, resolved_at=now()`；commit。
    - Post 失败 → 返回错误，diff 停在 2，可重试（journal 幂等）。
  - `RejectDiff`：`1/2 → 3`（记录 approved_by/resolution）；若 order 存在且 status=7 → `UPDATE deposit_orders SET status=6`。
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/deposit/ -count=1`

---

### Task 5: HTTP 入口（cmd/deposit）

**Files:**
- Modify: `cmd/deposit/main.go`
- Test: `cmd/deposit/main_test.go`

**Interfaces:**
- Consumes: Task 4 三个方法 + `ListDiffs`。
- Produces：

```
GET  /internal/deposit-diffs?tenant_id=t1&status=1
POST /internal/deposit-diffs/{id}/request-credit  {"tenant_id","operator_id","reason"}
POST /internal/deposit-diffs/{id}/approve-credit  {"tenant_id","operator_id","note"}
POST /internal/deposit-diffs/{id}/reject          {"tenant_id","operator_id","reason"}
```

- [ ] **Step 1: 写失败测试**：HTTP 全链路——下单 → 回调金额不符 → GET 列表见 1 条 → request(op1) 200 → approve(op1) 400 → approve(op2) 200 → GET status=3 列表见关闭。
- [ ] **Step 2: 运行确认失败**
- [ ] **Step 3: 实现**：路由注册与 handler 沿用现有 `writeJSON` / 400 错误风格；列表接口 `status` 缺省 0（全部），`limit` 固定 100。
- [ ] **Step 4: 运行通过**

Run: `go test ./cmd/deposit/ -count=1`

---

### Task 6: 收尾自检

- [ ] `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/deposit ./cmd/deposit` 无输出
- [ ] `go vet ./internal/deposit/ ./cmd/deposit/`
- [ ] `go test ./internal/deposit/ ./cmd/deposit/ -count=1` 全绿
- [ ] 输出改动文件清单与测试用例数，报告给主代理（不要 commit）
