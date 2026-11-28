# 02 游戏契约正式化 + 结算补单扫单 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 02 号「游戏接入与统一接口规范」的 M2 最小子集落成代码与文档：Round/Bet 状态常量、三轴能力声明 manifest 校验、结算意图本地凭证（`bet_settlements`）与结算补单扫单，使「记账成功但状态落库失败」的注单可由扫单自动补齐且不重复派彩。

**Architecture:** `SettleBet` 在记账前先落结算意图（bet_id 主键，win/payout 为幂等参数）；补单扫单按意图重放 `SettleBet`（本身已可重入），参数不一致（同 bet 不同 win/payout）拒绝重放。契约常量与 manifest 校验放 `internal/game/contract.go`，映射 02 v2.2 §2.6/§6.2/§6.3，不引入 Protobuf 依赖。

**Tech Stack:** Go 1.26（工具链 1.27.4）、pgx v5、PostgreSQL 真实库测试、`oklog/ulid/v2`。

**Spec:** 设计已在会话中确认；依据 `博彩平台开发文档/02_游戏插件规范与统一接口.md`（v2.2：§2.6 能力声明、§4.3 幂等、§6.2/6.3 数据契约、§6.5/6.6 插件接口）与 `28_数据库设计总纲.md` §7.3~7.4、`29_业务规则与领域模型总纲.md`（状态机口径）。

## Global Constraints

- M2 子集只实现 `lifecycle=A1 / settlement=B1 / participation=C1`（即时局、固定赔率、单人）；A2/A3/A4、Protobuf 传输、WASM 运行时、Host API 全部**不实现**，在契约文档中标注为后续。
- 状态数值以 28 §7.3/7.4 为准：rounds 1排期 2可下注 3封盘 4开奖中 5结算中 6已结算 7取消 8作废；bets 1待确认 2已接受 3拒绝 4已结算 5已取消 6已冲正。实现前先打开 28 号文档核对命名，不一致以文档为准并在报告中说明。
- 结算意图与账本跨 schema：意图先落库，`settle:<bet_id>` 分录幂等兜底；扫单只重放 `SettleBet`，不新增第二种派彩路径。
- 不新增第三方依赖；金额整数最小单位；错误风格 `fmt.Errorf("game: ...")`。
- **不要执行 git commit / git push**（主代理统一处理）。
- 仅运行 `go test ./internal/game/ -count=1`；**禁止** `go test ./...`（与并行工作流共享 PG）。
- 环境：`export PATH="/opt/homebrew/bin:$PATH"`；测试库 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`；schema `game` / `public_game` 由现有 helper 管理。

---

### Task 1: 结算意图表 + 测试接线

**Files:**
- Create: `db/game/migrations/002_settlements.sql`
- Modify: `internal/game/game_test.go`（setupGame 迁移应用改为列表循环：`001_init.sql`、`002_settlements.sql`）

**Interfaces:**
- Produces: 表 `bet_settlements(bet_id PK, tenant_id, win, payout_minor, created_at)`。

- [ ] **Step 1: 写迁移**

```sql
-- 002_settlements.sql — 结算意图（Saga 本地凭证，M2）
-- SettleBet 先落意图再记账；补单扫单按意图重放，参数不一致拒绝。
BEGIN;

CREATE TABLE bet_settlements (
  bet_id       text PRIMARY KEY,
  tenant_id    text NOT NULL,
  win          boolean NOT NULL,
  payout_minor bigint NOT NULL CHECK (payout_minor >= 0),
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_bet_settlements_tenant ON bet_settlements (tenant_id, created_at);

COMMIT;
```

- [ ] **Step 2: 测试接线**：`setupGame` 用循环应用 001 与 002（参照 `internal/deposit/order_test.go` 的列表写法）。
- [ ] **Step 3: 跑现有测试确认不回归**

Run: `go test ./internal/game/ -count=1`
Expected: PASS

---

### Task 2: 契约常量 + manifest 校验

**Files:**
- Create: `internal/game/contract.go`
- Create: `internal/game/contract_test.go`

**Interfaces:**
- Produces（Task 4 与外部使用）：

```go
type RoundKind int16
const (
    RoundKindInstant RoundKind = 1 // A1
    RoundKindHand    RoundKind = 2 // A3
    RoundKindTick    RoundKind = 3 // A4
)

const (
    RoundStatusScheduled int16 = 1
    RoundStatusOpen      int16 = 2
    RoundStatusLocked    int16 = 3
    RoundStatusDrawing   int16 = 4
    RoundStatusSettling  int16 = 5
    RoundStatusSettled   int16 = 6
    RoundStatusCancelled int16 = 7
    RoundStatusVoided    int16 = 8
)

const (
    BetStatusPending   int16 = 1
    BetStatusAccepted  int16 = 2
    BetStatusRejected  int16 = 3
    BetStatusSettled   int16 = 4
    BetStatusCancelled int16 = 5
    BetStatusReversed  int16 = 6
)

// Family 是三轴分类（02 §2.6）。
type Family struct {
    Lifecycle     string   // A1|A2|A3|A4
    Settlement    []string // B1..B6，顺序即计算顺序
    Participation string   // C1|C2|C3
}

// Manifest 是插件能力声明（02 §2.6，M2 子集）。
type Manifest struct {
    GameID       string
    Family       Family
    Capabilities []string
}

func (m Manifest) Validate() error
```

**校验规则（严格按 02 §2.6 表）：**
- `GameID` 非空；`Lifecycle` ∈ {A1,A2,A3,A4}；`Participation` ∈ {C1,C2,C3}；`Settlement` 非空且每项 ∈ {B1..B6}。
- 声明 `A2` → 必须含 `issue.schedule`、`issue.settle`。
- 声明 `A3` → 必须含 `table.join`、`table.leave`、`hand.actions`、`hand.snapshot`。
- 声明 `A4` → 必须含 `tick.settle`。
- 含 `B2` → 必须含 `paytable.evaluate`；含 `B6` → 必须含 `jackpot.contribute`。
- `C2` 无文档明示的能力名，不做额外要求（注释说明）。
- 错误信息包含缺失项名称。

**测试（先写失败测试）** `internal/game/contract_test.go`：

```go
func TestManifestA1Valid(t *testing.T)          // A1/B1/C1 + round.lifecycle, bet.validate → nil
func TestManifestUnknownLifecycle(t *testing.T) // lifecycle "A9" → error
func TestManifestA2RequiresIssueCaps(t *testing.T) // A2 缺 issue.settle → error 含 "issue.settle"
func TestManifestA3RequiresHandCaps(t *testing.T)  // A3 缺 hand.snapshot → error
func TestManifestA4RequiresTickSettle(t *testing.T)
func TestManifestB2AndB6RequireCaps(t *testing.T)  // B2/B6 缺对应能力 → error
```

- [ ] **Step 1: 写失败测试**
- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/game/ -run TestManifest -count=1 -v`

- [ ] **Step 3: 实现 contract.go**；顺手把 `game.go` 中触及的字面量状态（`2`/`4`）替换为常量（仅 PlaceBet/SettleBet 内）。
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/game/ -run TestManifest -count=1 -v`

---

### Task 3: SettleBet 落结算意图

**Files:**
- Modify: `internal/game/game.go`
- Test: `internal/game/game_test.go`

**Interfaces:**
- Produces: 私有 `recordSettlementIntent(ctx, tenantID, betID string, win bool, payout int64) error`。

**实现要点：**
- `SettleBet` 在状态/payout 校验之后、`JournalExists`/`Post` 之前调用 `recordSettlementIntent`；失败则返回错误（注单保持 status=2 可重试）。
- `recordSettlementIntent`：`INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor) VALUES ($1,$2,$3,$4) ON CONFLICT (bet_id) DO NOTHING`；随后 `SELECT win, payout_minor FROM bet_settlements WHERE bet_id=$1 AND tenant_id=$2`；读不到 → 错误；与入参不一致 → `fmt.Errorf("game: settlement intent mismatch for bet %s: stored win=%v payout=%d, requested win=%v payout=%d", ...)`，拒绝重放（防同 bet 参数被篡改）。

**测试（先写失败测试）：**
- `TestSettleRecordsIntent`：正常结算后 `bet_settlements` 一行，win/payout 与入参一致。
- `TestSettleRejectsConflictingIntent`：place 后手动 `INSERT INTO bet_settlements (bet_id, tenant_id, win, payout_minor) VALUES (...,'t1', true, 2000)`；调用 `SettleBet(..., win=false, payout=0)` → 错误含 "intent mismatch"；注单仍 2、钱包余额不变。

- [ ] **Step 1: 写失败测试**
- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/game/ -run 'TestSettleRecordsIntent|TestSettleRejectsConflictingIntent' -count=1 -v`

- [ ] **Step 3: 实现**
- [ ] **Step 4: 全包测试（含既有崩溃窗口用例）**

Run: `go test ./internal/game/ -count=1`
Expected: PASS

---

### Task 4: 结算补单扫单

**Files:**
- Modify: `internal/game/game.go`
- Test: `internal/game/game_test.go`

**Interfaces:**
- Produces:

```go
type SettlementSweepStats struct {
    Scanned   int
    Finalized int
    Errors    int
}

// SweepUnfinishedSettlements 重放 status=2 且有结算意图的注单（结算 Saga 补单）。
func (s *Store) SweepUnfinishedSettlements(ctx context.Context, lg *ledger.Store, limit int) (SettlementSweepStats, error)
```

**实现要点：**
- 扫描：`SELECT b.id, b.tenant_id, st.win, st.payout_minor FROM bets b JOIN bet_settlements st ON st.bet_id = b.id WHERE b.status = 2 ORDER BY b.id LIMIT $1`（limit<=0 → 100）。
- 逐单调用 `s.SettleBet(ctx, lg, tenantID, betID, win, payout)`；nil → `Finalized++`；错误 → `Errors++` 并记 lastErr，继续。
- 返回 `(stats, lastErr)`。

**测试（先写失败测试）：**
- `TestSweepFinalizesCrashWindow`：place（good ledger）→ 模拟崩溃窗口：手动 `lg.Post` 记 `settle:<betID>`（赢单 entries 与 SettleBet 相同）且 `INSERT bet_settlements`，但 bets 保持 2；sweep → `Finalized=1`，注单 4，钱包余额与只记一次账一致；再次 sweep → `Scanned=0`。
- `TestSweepSkipsBetsWithoutIntent`：place 后不结算 → sweep `Scanned=0`。
- `TestSweepContinuesOnError`：两条 2 状态注单，一条意图指向已取消注单或坏参数（如 payout<stake 赢单）→ Errors=1，另一条正常 Finalized=1（构造：第二条手动造 `bet_settlements` win=true payout=1 而 stake=1000 → SettleBet 拒绝 payout<stake）。

- [ ] **Step 1: 写失败测试**
- [ ] **Step 2: 运行确认失败**
- [ ] **Step 3: 实现**
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/game/ -count=1`

---

### Task 5: 契约文档

**Files:**
- Create: `docs/game-contract.md`

写 M2 子集契约（约 80–120 行，中文），要求：
- 声明范围：A1/B1/C1（即时局、固定赔率、单人），对齐 02 v2.2 章节号；未实现项（A2/A3/A4、B3–B6、C2/C3、Protobuf、WASM、Host API）列「后续」。
- 状态机：rounds 1–8、bets 1–6（与 28 §7.3/7.4 一致），并给出 PlaceBet/SettleBet/Sweep 的时序（含崩溃窗口与 `bet:<bet_id>`、`settle:<bet_id>` 幂等号、`bet_settlements` 意图）。
- 数据字段映射：02 §6.2 Round / §6.3 Bet/Win 的关键字段 ↔ 现有表列（round_id、round_no、status、result_code、result_meta、total_stake_minor、total_payout_minor、odds_snapshot、bet_items…）。
- Manifest 子集：给出本仓库 `Manifest` 可表达的 YAML 示例（family A1/B1/C1 + capabilities），说明校验规则来源 §2.6。
- 幂等口径：§4.3 + 本仓库的幂等键约定（客户端 idempotency_key → `bet_idempotency`；结算意图 → 参数一致性）。

- [ ] **Step 1: 写文档**（不要复制大段原文，写映射与约定）
- [ ] **Step 2: 自检**：状态数值与 28 一致；文档中提到的每张表/列真实存在（`grep` 迁移文件核对）。

---

### Task 6: 收尾自检

- [ ] `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/game` 无输出
- [ ] `go vet ./internal/game/`
- [ ] `go test ./internal/game/ -count=1 -v` 全绿（既有 12 个 + 新增用例）
- [ ] 输出改动文件清单与测试用例数、契约文档路径（不要 commit）
