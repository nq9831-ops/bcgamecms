# W07 营销活动与优惠引擎 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 实现首充/充值送、优惠券核销、赠金发放、打码累计与账本幂等释放的促销域核心。

**Architecture:** 促销库先提交事件与待处理凭证，再以固定 journal_no 调用 internal/ledger，最后条件更新本地状态；任何跨 schema 失败都保留可重试凭证。

**Tech Stack:** Go 1.26、PostgreSQL 17、pgx/v5、oklog/ulid/v2，均使用仓库现有依赖。

**Spec:** `docs/superpowers/specs/2026-11-28-w07-promo-engine-design.md`

## Global Constraints

- 工作目录固定为 `/Users/hc/Documents/bcgame-w07`，分支 `feat/w07-promo`。
- 只新增 `internal/promo/`、`db/promo/`、本计划/规格和 `docs/dev-tasks/reports/w07-report.md`。
- 不修改 `internal/ledger/`、`internal/deposit/`、`internal/game/`、`go.mod`、`go.sum`。
- 不新增第三方依赖，不运行 `go test ./...`，不 push。
- 用户尚未要求提交，本计划不执行 `git commit`；变更留给统一审计。
- 金额为整数 minor，UTC 时间，赠金桶 `4`，可用桶 `1`。
- 集成测试必须真实连接 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`，不允许 skip。
- 测试 schema 仅使用 `promo`、`public_promo`、`promo_ledger_down`。
- 导出符号有简短 GoDoc，错误使用 `fmt.Errorf("promo: ...: %w", err)`。

---

### Task 1: 建立促销迁移与真实数据库测试基座

**Files:**
- Create: `db/promo/migrations/001_init.sql`
- Create: `internal/promo/testutil_test.go`

**Interfaces:**
- Consumes: `db/ledger/migrations/001_init.sql`。
- Produces: `testEnv{store *Store, promoPool *pgxpool.Pool, ledgerPool *pgxpool.Pool, ledger *ledger.Store}`、`setupPromo(t)`、`runMigration(t, pool, path)`、`brokenLedger(t)`、`countRows(t, pool, query string) int`。

- [ ] **Step 1: 写迁移应用失败测试**

在 `internal/promo/testutil_test.go` 创建 helper，并让数据库不可达时直接失败：

```go
package promo

import (
    "context"
    "os"
    "testing"

    "github.com/jackc/pgx/v5/pgxpool"
)

const (
    promoDSN      = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo"
    promoLedgerDSN = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=public_promo"
    promoDownDSN   = "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=promo_ledger_down"
)

func mustPool(t *testing.T, envName, fallback string) *pgxpool.Pool {
    t.Helper()
    dsn := fallback
    if value := os.Getenv(envName); value != "" {
        dsn = value
    }
    pool, err := pgxpool.New(context.Background(), dsn)
    if err != nil {
        t.Fatalf("postgres pool: %v", err)
    }
    if err := pool.Ping(context.Background()); err != nil {
        pool.Close()
        t.Fatalf("postgres ping: %v", err)
    }
    return pool
}

func runMigration(t *testing.T, pool *pgxpool.Pool, path string) {
    t.Helper()
    body, err := os.ReadFile(path)
    if err != nil {
        t.Fatalf("read migration %s: %v", path, err)
    }
    if _, err := pool.Exec(context.Background(), string(body)); err != nil {
        t.Fatalf("apply migration %s: %v", path, err)
    }
}

func TestMigrationApplies(t *testing.T) {
    setupPromo(t)
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `export PATH="/opt/homebrew/bin:$PATH"; cd /Users/hc/Documents/bcgame-w07 && go test ./internal/promo -run TestMigrationApplies -count=1`

Expected: 因 `Store`/`setupPromo` 未定义或迁移文件不存在而失败。

- [ ] **Step 3: 实现迁移**

创建 `db/promo/migrations/001_init.sql`，包含以下表与约束：

```sql
BEGIN;

CREATE TABLE promo_campaigns (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    code text NOT NULL,
    type smallint NOT NULL CHECK (type BETWEEN 1 AND 3),
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 6),
    rules jsonb NOT NULL CHECK (jsonb_typeof(rules) = 'object'),
    rules_version integer NOT NULL DEFAULT 1 CHECK (rules_version > 0),
    start_at timestamptz NOT NULL,
    end_at timestamptz NOT NULL,
    per_user_limit integer NOT NULL DEFAULT 1 CHECK (per_user_limit > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, code),
    CHECK (end_at > start_at)
);

CREATE TABLE promo_deposit_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    deposit_order_id text NOT NULL,
    user_id text NOT NULL,
    currency text NOT NULL,
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, deposit_order_id)
);
CREATE INDEX idx_promo_deposit_user ON promo_deposit_events (tenant_id, user_id, created_at);

CREATE TABLE promo_coupons (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    campaign_id text NOT NULL REFERENCES promo_campaigns(id),
    code text NOT NULL UNIQUE,
    user_id text,
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 3),
    issued_at timestamptz NOT NULL DEFAULT now(),
    expire_at timestamptz NOT NULL,
    redeemed_at timestamptz,
    CHECK (redeemed_at IS NULL OR status = 2)
);
CREATE INDEX idx_promo_coupon_user ON promo_coupons (tenant_id, user_id, status);

CREATE TABLE promo_grants (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    campaign_id text NOT NULL REFERENCES promo_campaigns(id),
    coupon_id text UNIQUE REFERENCES promo_coupons(id),
    reward_minor bigint NOT NULL CHECK (reward_minor > 0),
    currency text NOT NULL,
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 3),
    idempotency_key text NOT NULL,
    journal_no text NOT NULL UNIQUE,
    expire_at timestamptz NOT NULL,
    issued_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key),
    CHECK (issued_at IS NULL OR status >= 2)
);
CREATE INDEX idx_promo_grant_user ON promo_grants (tenant_id, user_id, status);
CREATE INDEX idx_promo_grant_campaign_user ON promo_grants (campaign_id, user_id);

CREATE TABLE promo_wagering (
    grant_id text PRIMARY KEY REFERENCES promo_grants(id),
    required_minor bigint NOT NULL CHECK (required_minor >= 0),
    accrued_minor bigint NOT NULL DEFAULT 0 CHECK (accrued_minor >= 0),
    status smallint NOT NULL DEFAULT 1 CHECK (status BETWEEN 1 AND 2),
    release_journal_no text,
    released_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (accrued_minor <= required_minor),
    CHECK ((status = 1 AND released_at IS NULL) OR (status = 2 AND released_at IS NOT NULL AND release_journal_no IS NOT NULL))
);

COMMIT;
```

- [ ] **Step 4: 完成测试基座**

`setupPromo` 依次重建三个 schema，显式应用两份迁移，补种 `PLATFORM_PROMO_EXPENSE`，注册 cleanup；业务池使用 `TEST_PROMO_DATABASE_URL`，账本池使用 `TEST_LEDGER_DATABASE_URL`，故障池固定使用 `promoDownDSN`；`Store` 先以最小 `NewStore` 实现：

```go
type Store struct { pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }
```

账本副本种子：

```sql
INSERT INTO chart_of_accounts (subject, type, normal_side, description)
VALUES ('PLATFORM_PROMO_EXPENSE', 'expense', 'D', '活动赠金成本')
ON CONFLICT (subject) DO NOTHING;
INSERT INTO tenants (id, name, base_currency) VALUES ('t1', 'promo-test', 'CNY');
INSERT INTO tenants (id, name, base_currency) VALUES ('t2', 'promo-test-2', 'CNY');
```

`brokenLedger` 使用 `promoDownDSN` 创建空 schema 后返回 `ledger.NewStore(pool)`。

- [ ] **Step 5: 运行基座测试**

Run: `go test ./internal/promo -run TestMigrationApplies -count=1`

Expected: PASS，无 skip。

---

### Task 2: 实现规则解析与奖励计算

**Files:**
- Create: `internal/promo/rules.go`
- Create: `internal/promo/rules_test.go`

**Interfaces:**
- Produces: `campaignRules`、`parseRules(campaignType int16, raw []byte) (campaignRules, error)`、`rewardMinor(base int64, rules campaignRules) (int64, error)`、`wageringRequired(reward int64, rules campaignRules) (int64, error)`。

- [ ] **Step 1: 写失败测试**

```go
func TestPercentRewardUsesFloorAndCap(t *testing.T) {
    rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"percent","percent_bp":3333,"max_reward_minor":100},
        "constraint":{"turnover_multiple":2,"expire_seconds":60}
    }`))
    if err != nil { t.Fatal(err) }
    got, err := rewardMinor(101, rules)
    if err != nil { t.Fatal(err) }
    if got != 33 { t.Fatalf("reward=%d want 33", got) }
    got, err = rewardMinor(1000, rules)
    if err != nil { t.Fatal(err) }
    if got != 100 { t.Fatalf("capped reward=%d want 100", got) }
}

func TestCouponRejectsPercentReward(t *testing.T) {
    _, err := parseRules(3, []byte(`{
        "reward":{"calc":"percent","percent_bp":1000,"max_reward_minor":100},
        "constraint":{"turnover_multiple":1,"expire_seconds":60}
    }`))
    if err == nil { t.Fatal("coupon percent reward must fail") }
}

func TestFixedReward(t *testing.T) {
    rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"fixed","fixed_minor":25,"max_reward_minor":100},
        "constraint":{"turnover_multiple":1,"expire_seconds":60}
    }`))
    if err != nil { t.Fatal(err) }
    got, err := rewardMinor(1, rules)
    if err != nil { t.Fatal(err) }
    if got != 25 { t.Fatalf("reward=%d want 25", got) }
}

func TestRewardAndWageringOverflowRejected(t *testing.T) {
    rules, err := parseRules(2, []byte(`{
        "trigger":{"min_amount_minor":1},
        "reward":{"calc":"percent","percent_bp":10000,"max_reward_minor":9223372036854775807},
        "constraint":{"turnover_multiple":2,"expire_seconds":60}
    }`))
    if err != nil { t.Fatal(err) }
    if _, err := rewardMinor(9223372036854775807, rules); err == nil {
        t.Fatal("reward overflow must fail")
    }
    rules.Reward.Calc = "fixed"
    rules.Reward.FixedMinor = 9223372036854775807
    rules.Reward.PercentBP = 0
    if _, err := wageringRequired(9223372036854775807, rules); err == nil {
        t.Fatal("wagering overflow must fail")
    }
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/promo -run 'TestPercentRewardUsesFloorAndCap|TestCouponRejectsPercentReward' -count=1`

Expected: `undefined: parseRules`。

- [ ] **Step 3: 实现最小规则引擎**

`rules.go` 定义 JSON 结构并校验：

```go
type campaignRules struct {
    Trigger struct {
        MinAmountMinor int64 `json:"min_amount_minor"`
        MaxAmountMinor int64 `json:"max_amount_minor"`
    } `json:"trigger"`
    Reward struct {
        Calc           string `json:"calc"`
        PercentBP      int64  `json:"percent_bp"`
        FixedMinor     int64  `json:"fixed_minor"`
        MaxRewardMinor int64  `json:"max_reward_minor"`
    } `json:"reward"`
    Constraint struct {
        TurnoverMultiple int64 `json:"turnover_multiple"`
        ExpireSeconds    int64 `json:"expire_seconds"`
    } `json:"constraint"`
}
```

校验 calc 仅为 `fixed/percent`，两种奖励字段互斥，percent_bp 为 `1..10000`，fixed/max/expire 为正，turnover_multiple 非负，max 不小于 min；券只允许 fixed。百分比使用 `base * percent_bp / 10000` 的整数 floor，乘法前检查 `base > math.MaxInt64/percent_bp`，再应用上限。打码要求同样检查溢出。

- [ ] **Step 4: 运行规则测试**

Run: `go test ./internal/promo -run 'TestPercentReward|TestFixedReward|TestCouponRejects|TestRewardAndWageringOverflowRejected' -count=1`

Expected: PASS。

---

### Task 3: 实现充值事件、活动判定与赠金发放 Saga

**Files:**
- Create: `internal/promo/store.go`
- Modify: `internal/promo/testutil_test.go`
- Create: `internal/promo/deposit_test.go`

**Interfaces:**
- Consumes: Task 2 规则函数、`ledger.CreateAccount`、`ledger.EnsurePlatformAccount`、`ledger.Post`、`ledger.JournalExists`。
- Produces: `Grant`、状态/错误常量、`(*Store).EvaluateDeposit(ctx, lg, tenantID, userID, currency string, amountMinor int64, depositOrderID string) ([]Grant, error)`、`(*Store).issueGrant(ctx context.Context, lg *ledger.Store, grant Grant) (Grant, error)`、`seedFirstCampaign(t, env, minAmountMinor, rewardMinor, turnoverMultiple int64)`、`seedReloadCampaign(t, env, perUserLimit int, rewardMinor, turnoverMultiple int64)`。

- [ ] **Step 1: 写首充、上限、幂等失败测试**

```go
func TestEvaluateDepositFirstHitAndDuplicate(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedFirstCampaign(t, env, 100, 20, 2)
    grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-1")
    if err != nil { t.Fatal(err) }
    if len(grants) != 1 || grants[0].RewardMinor != 20 || grants[0].Status != GrantStatusIssued {
        t.Fatalf("grants=%+v", grants)
    }
    again, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-1")
    if err != nil { t.Fatal(err) }
    if len(again) != 1 || again[0].ID != grants[0].ID { t.Fatalf("duplicate=%+v", again) }
    if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants`); got != 1 {
        t.Fatalf("grants=%d want 1", got)
    }
    if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
        t.Fatalf("journals=%d want 1", got)
    }
    walletID, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
    if err != nil { t.Fatal(err) }
    _, _, _, bonus, err := env.ledger.GetBalance(ctx, walletID)
    if err != nil { t.Fatal(err) }
    if bonus != 20 { t.Fatalf("bonus_locked=%d want 20", bonus) }
}

func TestFirstDepositBelowThresholdDoesNotPoisonEligibility(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedFirstCampaign(t, env, 100, 20, 1)
    first, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 50, "dep-low")
    if err != nil { t.Fatal(err) }
    if len(first) != 0 { t.Fatalf("first=%+v", first) }
    second, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-high")
    if err != nil { t.Fatal(err) }
    if len(second) != 0 { t.Fatalf("second must not be first deposit: %+v", second) }
}

func TestEvaluateDepositPerUserLimit(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedReloadCampaign(t, env, 1, 10, 1)
    for _, id := range []string{"dep-1", "dep-2"} {
        grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, id)
        if err != nil { t.Fatal(err) }
        if id == "dep-1" && len(grants) != 1 { t.Fatalf("first=%+v", grants) }
        if id == "dep-2" && len(grants) != 0 { t.Fatalf("over limit=%+v", grants) }
    }
}

func TestEvaluateDepositConflictingReplayRejected(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedReloadCampaign(t, env, 1, 10, 1)
    if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-same"); err != nil {
        t.Fatal(err)
    }
    if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 200, "dep-same"); err == nil {
        t.Fatal("same deposit id with changed amount must fail")
    }
    if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
        t.Fatalf("journals=%d want 1", got)
    }
}

func TestEvaluateDepositTenantIsolation(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedReloadCampaign(t, env, 1, 10, 1)
    grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t2", "u1", "CNY", 100, "dep-t2")
    if err != nil { t.Fatal(err) }
    if len(grants) != 0 { t.Fatalf("cross-tenant grants=%+v", grants) }
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/promo -run 'TestEvaluateDeposit|TestFirstDeposit' -count=1`

Expected: `EvaluateDeposit` 未定义。

- [ ] **Step 3: 实现本地凭证与发放**

`store.go` 使用一个本地事务完成用户咨询锁、充值事件幂等写入、首充计数、有效活动快照、每用户上限和 grant/wagering 创建。活动时间与事件 `created_at` 比较；已存在 pending grant 即使活动后来结束也允许恢复。

发放使用：

```go
entries := []ledger.Entry{
    {AccountID: expenseID, Bucket: 1, Direction: "D", Amount: grant.RewardMinor},
    {AccountID: walletID, Bucket: 4, Direction: "C", Amount: grant.RewardMinor},
}
params := ledger.PostParams{
    TenantID: tenantID, JournalNo: grant.JournalNo, BizType: "bonus",
    BizRef: grant.ID, Currency: grant.Currency, OperatorType: 1, OperatorID: "promo",
    Entries: entries,
}
```

先 `JournalExists`，再 `Post`；`Post` 错误后再次 `JournalExists`。成功后条件更新 grant `1→2`。零打码要求的自动释放接线在 Task 5 完成，Task 3 暂不引用尚未定义的 `Release`。

- [ ] **Step 4: 运行充值测试**

Run: `go test ./internal/promo -run 'TestEvaluateDeposit|TestFirstDeposit' -count=1`

Expected: PASS。

- [ ] **Step 5: 增加账本宕机恢复测试**

```go
func TestEvaluateDepositLedgerDownThenRetry(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedFirstCampaign(t, env, 100, 20, 1)
    if _, err := env.store.EvaluateDeposit(ctx, brokenLedger(t), "t1", "u1", "CNY", 100, "dep-down"); err == nil {
        t.Fatal("ledger outage must fail")
    }
    if got := countRows(t, env.promoPool, `SELECT count(*) FROM promo_grants WHERE status=1`); got != 1 {
        t.Fatalf("pending grants=%d want 1", got)
    }
    grants, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-down")
    if err != nil { t.Fatal(err) }
    if len(grants) != 1 || grants[0].Status != GrantStatusIssued { t.Fatalf("retry=%+v", grants) }
    if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals`); got != 1 {
        t.Fatalf("journals=%d want 1", got)
    }
}
```

- [ ] **Step 6: 运行故障测试**

Run: `go test ./internal/promo -run TestEvaluateDepositLedgerDownThenRetry -count=1`

Expected: PASS。

---

### Task 4: 实现优惠券原子核销与恢复

**Files:**
- Create: `internal/promo/coupon.go`
- Create: `internal/promo/coupon_test.go`

**Interfaces:**
- Consumes: Task 3 的 `issueGrant`、grant 幂等键。
- Produces: `ErrCouponAlreadyRedeemed`、`ErrCouponExpired`、`ErrCouponNotFound`、`ErrCouponNotAssigned`、`(*Store).RedeemCoupon(ctx, lg, tenantID, userID, code string) (Grant, error)`、`seedCouponCampaign(t, env, campaignID string, rewardMinor int64)`；helper 创建 `coupon-1/WELCOME` 与 `coupon-expired/EXPIRED` 两张未使用券。

- [ ] **Step 1: 写重复与过期失败测试**

```go
func TestRedeemCouponRejectsDuplicate(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedCouponCampaign(t, env, "c1", 50)
    grant, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME")
    if err != nil { t.Fatal(err) }
    if grant.Status != GrantStatusIssued { t.Fatalf("grant=%+v", grant) }
    if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "WELCOME"); err == nil {
        t.Fatal("duplicate redemption must fail")
    }
}

func TestRedeemCouponRejectsExpired(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedCouponCampaign(t, env, "c1", 50)
    if _, err := env.promoPool.Exec(ctx, `UPDATE promo_coupons SET expire_at=now()-interval '1 second' WHERE code='EXPIRED'`); err != nil {
        t.Fatal(err)
    }
    if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u1", "EXPIRED"); err == nil {
        t.Fatal("expired redemption must fail")
    }
    var status int16
    if err := env.promoPool.QueryRow(ctx, `SELECT status FROM promo_coupons WHERE code='EXPIRED'`).Scan(&status); err != nil {
        t.Fatal(err)
    }
    if status != CouponStatusExpired { t.Fatalf("status=%d want 3", status) }
}

func TestRedeemCouponRejectsOtherUser(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedCouponCampaign(t, env, "c1", 50)
    if _, err := env.promoPool.Exec(ctx, `UPDATE promo_coupons SET user_id='u1' WHERE id='coupon-1'`); err != nil {
        t.Fatal(err)
    }
    if _, err := env.store.RedeemCoupon(ctx, env.ledger, "t1", "u2", "WELCOME"); err == nil {
        t.Fatal("coupon assigned to another user must fail")
    }
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/promo -run TestRedeemCoupon -count=1`

Expected: `RedeemCoupon` 未定义。

- [ ] **Step 3: 实现核销 Saga**

先读取券与活动；状态 2 时仅允许关联 pending grant 恢复，已发放则返回重复错误。状态 1 时按用户+活动加咨询锁，重新 `FOR UPDATE` 读取并校验归属、活动、有效期和次数上限；事务内更新券 `1→2` 并创建 grant/wagering，提交后调用 `issueGrant`。券幂等键为 `promo:coupon:<couponID>:<campaignID>`。

- [ ] **Step 4: 运行核销测试**

Run: `go test ./internal/promo -run TestRedeemCoupon -count=1`

Expected: PASS。

- [ ] **Step 5: 写并运行核销账本恢复测试**

第一次使用 `brokenLedger` 必须失败且券状态为 2、grant 为 1；第二次使用健康账本必须成功；第三次返回重复错误；账本 journal 数保持 1。

Run: `go test ./internal/promo -run TestRedeemCouponLedgerDownThenRetry -count=1`

Expected: PASS。

---

### Task 5: 实现 FIFO 打码累计与 Release

**Files:**
- Create: `internal/promo/turnover.go`
- Modify: `internal/promo/store.go`
- Create: `internal/promo/turnover_test.go`

**Interfaces:**
- Consumes: Task 3 的 `Grant` 与账本调用。
- Produces: `WageringStatusActive/Completed`、`ErrWageringIncomplete`、`(*Store).AccrueTurnover(ctx, lg, tenantID, userID string, stakeMinor int64) ([]Grant, error)`、`(*Store).Release(ctx, lg, tenantID, userID, grantID string) error`。

- [ ] **Step 1: 写跨笔累计与释放失败测试**

```go
func TestAccrueTurnoverAcrossBetsReleasesOnce(t *testing.T) {
    env := setupPromo(t)
    ctx := context.Background()
    seedFirstCampaign(t, env, 100, 20, 2)
    if _, err := env.store.EvaluateDeposit(ctx, env.ledger, "t1", "u1", "CNY", 100, "dep-1"); err != nil {
        t.Fatal(err)
    }
    for _, stake := range []int64{10, 15, 15} {
        released, err := env.store.AccrueTurnover(ctx, env.ledger, "t1", "u1", stake)
        if err != nil { t.Fatal(err) }
        if stake < 15 && len(released) != 0 { t.Fatalf("early release=%+v", released) }
        if stake == 15 && len(released) != 0 && len(released) != 1 { t.Fatalf("released=%+v", released) }
    }
    walletID, err := env.ledger.CreateAccount(ctx, "t1", "u1", "CNY")
    if err != nil { t.Fatal(err) }
    available, _, _, bonus, err := env.ledger.GetBalance(ctx, walletID)
    if err != nil { t.Fatal(err) }
    if available != 20 || bonus != 0 { t.Fatalf("available/bonus=%d/%d want 20/0", available, bonus) }
    var status int16
    var accrued int64
    if err := env.promoPool.QueryRow(ctx, `SELECT status, accrued_minor FROM promo_wagering`).Scan(&status, &accrued); err != nil {
        t.Fatal(err)
    }
    if status != WageringStatusCompleted || accrued != 40 { t.Fatalf("status/accrued=%d/%d", status, accrued) }
    if got := countRows(t, env.ledgerPool, `SELECT count(*) FROM ledger_journals WHERE journal_no LIKE 'promo-release:%'`); got != 1 {
        t.Fatalf("release journals=%d want 1", got)
    }
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/promo -run TestAccrueTurnoverAcrossBetsReleasesOnce -count=1`

Expected: `AccrueTurnover` 未定义。

- [ ] **Step 3: 实现累计与释放**

查询已发放、未过期、未完成 wagering，按 `expire_at, grant_id` 排序 `FOR UPDATE` 取首条；计算 `next = accrued + min(stake, required-accrued)` 避免溢出，先提交累计。达标后调用 `Release`。

`Release` 锁定 grant/wagering，校验归属和状态；不存在 `promo-release:<grantID>` 时调用：

```go
entries := []ledger.Entry{
    {AccountID: walletID, Bucket: 4, Direction: "D", Amount: grant.RewardMinor},
    {AccountID: walletID, Bucket: 1, Direction: "C", Amount: grant.RewardMinor},
}
```

成功后条件更新 wagering `1→2`，写释放号和时间。随后修改 `store.go` 的 `issueGrant`：本地状态提交后读取 `required_minor`，若为 0 则调用 `Release`，保证无打码赠金立即解锁且释放失败可重试。

- [ ] **Step 4: 运行累计测试**

Run: `go test ./internal/promo -run TestAccrueTurnoverAcrossBetsReleasesOnce -count=1`

Expected: PASS。

- [ ] **Step 5: 写并运行释放故障恢复测试**

发放 20、要求 40；累计 40 时用 `brokenLedger` 必须失败，wagering 仍为 1 且 accrued=40，bonus_locked 仍为 20；健康重试 `AccrueTurnover(..., 0)` 必须释放一次，available=20、bonus_locked=0，release journal 数为 1。

Run: `go test ./internal/promo -run TestReleaseLedgerDownThenRetry -count=1`

Expected: PASS。

- [ ] **Step 6: 写并运行 FIFO 测试**

使用 `seedReloadCampaign(t, env, 2, 20, 2)`，对 `dep-1`、`dep-2` 各发放一笔要求 40 的奖励；第一笔 stake=50 时第一笔 accrued=40 并释放，第二笔 accrued=0；第二笔 stake=40 时第二笔释放。确认单笔 stake 未拆分。

Run: `go test ./internal/promo -run TestAccrueTurnoverFIFO -count=1`

Expected: PASS。

- [ ] **Step 7: 写并运行未达标释放测试**

发放后不累计流水，直接 `Release` 必须返回 `ErrWageringIncomplete`，账本不产生 release journal，wagering 仍为 1；负数 stake 必须报错且 accrued 不变。另创建 `turnover_multiple=0` 的活动，发放后必须立即产生一笔 release journal，available 等于奖励、bonus_locked 为 0。

Run: `go test ./internal/promo -run 'TestReleaseBeforeRequirement|TestAccrueTurnoverRejectsNegative|TestZeroWageringReleasesOnGrant' -count=1`

Expected: PASS。

---

### Task 6: 全量验收、范围检查与报告

**Files:**
- Create: `docs/dev-tasks/reports/w07-report.md`

**Interfaces:**
- Consumes: Task 1–5 的全部实现与测试。
- Produces: W07 交付报告及活动/流水口径表。

- [ ] **Step 1: 格式化并检查差异**

Run:

```bash
export PATH="/opt/homebrew/bin:$PATH"
cd /Users/hc/Documents/bcgame-w07
gofmt -w ./internal/promo
gofmt -l ./internal/promo
git diff --check
git status --short
```

Expected: gofmt 无输出，diff check 通过，变更仅在允许范围。

- [ ] **Step 2: 静态检查**

Run: `go vet ./internal/promo/`

Expected: 退出码 0。

- [ ] **Step 3: 运行全部促销测试**

Run: `go test ./internal/promo/ -count=1`

Expected: 全部 PASS，输出无 `SKIP`。

- [ ] **Step 4: 编写报告**

报告必须包含：

1. 分支与 worktree。
2. 迁移、接口、测试文件与测试名清单。
3. gofmt/vet/test 原始关键输出。
4. 活动类型表：首充、充值送、优惠券的触发、奖励、限制。
5. 流水口径表：有效投注由调用方保证、FIFO、单笔单奖励、封顶、释放分录、失败重试。
6. 设计取舍：本地凭证 Saga、首充事件表、AccrueTurnover 增加 lg。
7. 审计期申请：账本注册 `PLATFORM_PROMO_EXPENSE`；充值/结算接线；注单级打码幂等；过期回收/风控/预算/后台。

- [ ] **Step 5: 复核报告与所有权**

Run:

```bash
git status --short
git diff --check
```

使用 Grep 工具搜索 `internal/promo` 下的 `t.Skip`。

Expected: 无 skip，无冻结区修改，报告与口径表完整。
