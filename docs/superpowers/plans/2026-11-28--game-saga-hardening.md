# M2 游戏内核 Saga 加固（注单先凭证 + 结算可重入）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `PlaceBet` 冻结与落注单之间、`SettleBet` 记账与落状态之间发生崩溃时不再依赖客户端重试恶化：下注改「先落本地凭证（bet_idempotency 认领）再冻结」，结算改「JournalExists 判重 + 状态条件更新」，两端都可按同键重试恰好一次。

**Architecture:** 账本在独立 schema（ADR-002），跨库非原子；对齐提现侧已落地的「认领优先 + 行锁 + 账本真实性复核」模式。`bet_idempotency` 无外键指向 `bets`，因此可以先插认领再建注单。结算侧以 `ledger_idempotency.journal_id IS NOT NULL`（`ledger.Store.JournalExists`）为记账是否真实提交的唯一依据。

**Tech Stack:** Go 1.26（工具链 1.27.4）、pgx v5、PostgreSQL 真实库测试、`oklog/ulid/v2`。

**Spec:** 设计已在会话中批准；需求依据 `docs/开发路线图.md` §二.F 与 ADR-002（跨 schema 原子性 Saga）。

## Global Constraints

- 账本 journal 号：下注 `bet:<bet_id>`（注意：**改为 bet_id**，不再用客户端幂等键——幂等键重复已由认领表短路，bet_id 全局唯一且 ULID 无碰撞）；结算 `settle:<bet_id>`。
- 状态枚举沿用现有：bets 1待确认 2已接受 3拒绝 4已结算 5已取消 6已冲正；rounds 2=可下注。
- 金额整数最小单位；`payout >= stake`（赢）由服务端校验，非法参数拒绝。
- 不新增迁移（`bet_idempotency` 无 FK，已有 PK `(tenant_id, idempotency_key)`）。
- 错误风格沿用 `fmt.Errorf("game: ...")` / `errors.New("game: ...")`。
- **不要执行 git commit**（由主代理统一审查后提交）。
- 仅运行本工作流相关测试：`go test ./internal/game/ -count=1`；不要跑 `go test ./...`（与并行工作流共享 PG，避免 schema 冲突）。
- 环境：`export PATH="/opt/homebrew/bin:$PATH"`；测试库 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`；测试 schema `game/public_game`（现有 helper 已处理）。

---

### Task 1: PlaceBet 认领优先 + 崩溃窗口自愈

**Files:**
- Modify: `internal/game/game.go`（`PlaceBet` 重写，新增私有 `claimBet` / `completeClaim` 辅助）
- Test: `internal/game/game_test.go`

**Interfaces:**
- Consumes: `ledger.Store.CreateAccount`、`GetBalance`、`Post`、`JournalExists`（已存在）；`rounds` 表 status=2 校验。
- Produces: `PlaceBet` 签名不变：

```go
func (s *Store) PlaceBet(ctx context.Context, lg *ledger.Store, tenantID, userID, roundID, gameID, tableID, currency string, stake int64, odds, betType, selection, idempotencyKey string) (string, error)
```

**新流程（实现目标形态）：**

1. 校验 `stake > 0`。
2. 快速路径：查 `bet_idempotency (tenant,key)`；命中 → 走 `completeClaim`（自愈），返回已有 betID。
3. 校验回合存在且 `status=2`。
4. 生成 `betID := ulid.Make().String()`；`INSERT INTO bet_idempotency ... ON CONFLICT DO NOTHING`；冲突则重新 `SELECT bet_id`（并发对端赢了）。
5. `completeClaim(ctx, lg, tenantID, userID, roundID, gameID, tableID, currency, idempotencyKey, stake, odds, betType, selection, betID)`：
   - tx：`SELECT bet_id FROM bet_idempotency WHERE tenant_id,key FOR UPDATE` 取回/确认认领 id；
   - 若 `bets` 已有该 id → commit，返回（已完整落单）；
   - `frozen, err := lg.JournalExists(ctx, "bet:"+betID)`；err → 返回错误（认领保留，同键重试治愈）；
   - 若未冻结：`CreateAccount` → `GetBalance` 预检（不足 → `abandon`：复查 JournalExists 仍为假则 DELETE 认领并 commit，返回「余额不足」）→ `lg.Post` 冻结（失败：若 JournalExists 显示已提交则继续，否则 abandon 返回错误）；
   - tx 内 `INSERT bets (status=2)` + `INSERT bet_items (item_no=1)`；commit。
6. 返回 betID。

**测试（先写失败测试）：**

```go
// 账本宕机 → 无残骸、不冻结；恢复后同键重试 → 恰好一单、冻结一次
func TestPlaceBetLedgerDownThenHeals(t *testing.T)

// 模拟崩溃窗口：先手动插认领行（bet_id 已生成、bets 无行）→ 同键重试补全注单并只冻结一次
func TestPlaceBetHealsMissingBet(t *testing.T)

// 并发同键两次 → 同一 betID、一条 bets、冻结一次
func TestPlaceBetConcurrentSameKey(t *testing.T)

// 余额不足 → 错误、无认领残留、余额不变
func TestPlaceBetInsufficientLeavesNoClaim(t *testing.T)
```

关键断言口径：冻结后余额 `available = 初始 - stake`、`frozen = stake`；重复重试后余额不变。

测试需要：`brokenLedgerStore(t)`（`search_path=game_ledger_down`，参照 `internal/withdraw/withdraw_test.go` 的 `brokenLedgerStore` 写法）、`setupGame(t)`（现有 helper 负责迁移 + 种子回合，回合 status=2）。

- [ ] **Step 1: 写失败测试**（4 个用例完整代码，复用现有 setup/seed）
- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/game/ -run 'TestPlaceBet' -count=1 -v`
Expected: 新用例 FAIL（如 `TestPlaceBetHealsMissingBet`：旧实现重试命中幂等短路直接返回 betID，bets 表仍为 0 行）

- [ ] **Step 3: 重写 PlaceBet + 辅助函数**
- [ ] **Step 4: 运行通过**

Run: `go test ./internal/game/ -run 'TestPlaceBet' -count=1 -v`
Expected: PASS

---

### Task 2: SettleBet 可重入（JournalExists + 条件更新）

**Files:**
- Modify: `internal/game/game.go`（`SettleBet` 重写）
- Test: `internal/game/game_test.go`

**Interfaces:**
- Produces: `SettleBet` 签名不变：

```go
func (s *Store) SettleBet(ctx context.Context, lg *ledger.Store, tenantID, betID string, win bool, payout int64) error
```

**新流程：**

1. 加载注单（user/currency/stake/status）；不存在 → 错误。
2. `status == 4` → 直接返回 nil（幂等成功）。
3. `status != 2` → 错误「not in accepted status」。
4. `win && payout < stake` → 错误（连赢派彩不可低于本注）。
5. 组装分录（与现状一致：赢 = frozen↓ + available↑ payout + revenue↓ profit；输 = frozen↓ + revenue↑ stake）。
6. `exists, err := lg.JournalExists(ctx, "settle:"+betID)`；err → 返回错误；`!exists` → `Post`（失败直接返回错误，状态保持 2，可重试）。
7. 事务：`UPDATE bets SET status=4, ... WHERE id AND tenant AND status=2`；0 行 → 事务内重读状态，若已是 4 → commit 返回 nil，否则返回错误；`UPDATE bet_items SET status/payout WHERE bet_id AND item_no=1`；commit。

**测试（先写失败测试）：**

```go
// 账本宕机 → 结算报错、状态仍 2、余额不动；恢复后重试 → 已结算、派彩一次
func TestSettleLedgerDownThenRetry(t *testing.T)

// 崩溃窗口：先手动 Post("settle:"+betID) 记好账，但 bets 仍 status=2 → SettleBet 不重复记账、直接落状态
func TestSettleHealsJournalWithoutStatus(t *testing.T)

// 重复结算 → 第二次返回 nil 且余额不变（现实现会报「already settled」并已满足不重复派彩，测试锁定为 nil 语义）
func TestSettleIdempotentOnSettledBet(t *testing.T)

// payout < stake 的赢单 → 拒绝，余额不动
func TestSettleRejectsPayoutBelowStake(t *testing.T)
```

- [ ] **Step 1: 写失败测试**（4 个用例）
- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/game/ -run 'TestSettle' -count=1 -v`
Expected: 新用例 FAIL

- [ ] **Step 3: 重写 SettleBet**
- [ ] **Step 4: 全包测试通过（含既有赢/输/非法状态用例）**

Run: `go test ./internal/game/ -count=1`
Expected: PASS

---

### Task 3: 收尾自检

- [ ] `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/game` 无输出
- [ ] `go vet ./internal/game/`
- [ ] `go test ./internal/game/ -count=1 -v` 全绿
- [ ] 输出改动文件清单与测试用例数，报告给主代理（不要 commit）
