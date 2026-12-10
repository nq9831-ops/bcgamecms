package betops

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

type fakeDiff struct {
	mu    sync.Mutex
	count int
}

func (d *fakeDiff) OpenDiff(ctx context.Context, tenantID, bizType, bizRef, currency string, amountMinor int64, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.count++
	return nil
}

func recalcStore(t *testing.T) (*Store, *fakeLedger, *fakeDiff) {
	t.Helper()
	pool, schema := newTestEnv(t)
	s, err := NewStore(pool, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	lg := newFakeLedger()
	df := &fakeDiff{}
	aud := &fakeAudit{}
	s.WithLedger(lg).WithDiffSink(df).WithAuditSink(aud)
	s.WithRevenueAccount(func(ctx context.Context, tenantID, currency string) (int64, error) { return 9999, nil })
	return s, lg, df
}

func seedSettledBet(t *testing.T, pool *pgxpool.Pool, id string, payout int64) {
	t.Helper()
	ctx := context.Background()
	var pv any
	if payout > 0 {
		pv = payout
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bets
		(id,tenant_id,user_id,round_id,game_id,table_id,currency,total_stake_minor,total_payout_minor,odds_snapshot,status,source)
		VALUES ($1,'t1','u1','r1','dice','tb1','CNY',100,$2,'{}',4,1)`, id, pv); err != nil {
		t.Fatal(err)
	}
}

func TestRecalcReasonsAndNoChange(t *testing.T) {
	s, _, _ := recalcStore(t)
	seedSettledBet(t, s.pool, "rb1", 200)
	ctx := context.Background()
	if _, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb1", ReasonCode: "free", RuleVersion: "v2", CorrectedPayoutMinor: 300, WalletAccountID: 100}); err == nil {
		t.Fatal("free-text reason must be rejected")
	}
	// no change: corrected equals original payout
	res, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb1", ReasonCode: "BOB_RECALC_ODDS_WRONG", RuleVersion: "v2", CorrectedPayoutMinor: 200, WalletAccountID: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !res.NoChange {
		t.Fatalf("expected no-change, got diff=%d", res.Diff)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM bet_adjustments WHERE bet_id='rb1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("no-change must create no adjustment, got %d", count)
	}
}

func TestRecalcDiffEntryAndIdempotency(t *testing.T) {
	s, lg, _ := recalcStore(t)
	seedSettledBet(t, s.pool, "rb2", 200)
	ctx := context.Background()
	// corrected 300 → payout shortfall of +100: player credited, revenue debited
	res, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb2", ReasonCode: "BOB_RECALC_DRAW_CORRECT", RuleVersion: "v2", CorrectedPayoutMinor: 300, WalletAccountID: 100, OperatorID: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Diff != 100 || res.NoChange {
		t.Fatalf("bad result: %+v", res)
	}
	entries := lg.entry("bob-recalc:" + res.AdjustmentID)
	if len(entries) != 2 || entries[0].Direction != "C" || entries[0].Amount != 100 || entries[1].Direction != "D" {
		t.Fatalf("bad diff entries: %+v", entries)
	}
	// original payout must not be modified
	var payout int64
	if err := s.pool.QueryRow(ctx, `SELECT total_payout_minor FROM bets WHERE id='rb2'`).Scan(&payout); err != nil || payout != 200 {
		t.Fatalf("original payout modified: %d err=%v", payout, err)
	}
	// idempotent replay: same request → no new adjustment
	res2, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb2", ReasonCode: "BOB_RECALC_DRAW_CORRECT", RuleVersion: "v2", CorrectedPayoutMinor: 300, WalletAccountID: 100, OperatorID: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if !res2.NoChange || res2.AdjustmentID != res.AdjustmentID {
		t.Fatalf("idempotency broken: %+v", res2)
	}
	if lg.calls != 1 {
		t.Fatalf("duplicate ledger post calls=%d", lg.calls)
	}
}

func TestRecalcRecoveryShortfall(t *testing.T) {
	s, _, df := recalcStore(t)
	seedSettledBet(t, s.pool, "rb3", 500)
	ctx := context.Background()
	// corrected 200 → recovery of 300 → diff pool row
	res, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb3", ReasonCode: "BOB_RECALC_ODDS_WRONG", RuleVersion: "v3", CorrectedPayoutMinor: 200, WalletAccountID: 100, OperatorID: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Shorted || res.Diff != -300 || df.count != 1 {
		t.Fatalf("shortfall not parked: %+v diffCount=%d", res, df.count)
	}
}

func TestBatchRecalcResumable(t *testing.T) {
	s, _, _ := recalcStore(t)
	ctx := context.Background()
	// corrected resolver returns 0 (no change) so batch just advances cursor
	s.WithCorrectedPayoutResolver(func(ctx context.Context, tenantID, betID, roundID string) (int64, bool, error) {
		return 0, false, nil
	})
	prog, err := s.StartBatchRecalc(ctx, BatchRecalcRequest{TenantID: "t1", RoundID: "r1", ReasonCode: "BOB_RECALC_PROVIDER", RuleVersion: "v2", BatchID: "batch1", OperatorID: "ops"})
	if err != nil {
		t.Fatal(err)
	}
	if prog.BatchID != "batch1" || prog.ReasonCode != "BOB_RECALC_PROVIDER" {
		t.Fatalf("bad progress: %+v", prog)
	}
	// no settled bets seeded → chunk marks done
	prog, processed, err := s.RunBatchChunk(ctx, "t1", "batch1")
	if err != nil || processed != 0 || !prog.Done {
		t.Fatalf("batch done failed: prog=%+v processed=%d err=%v", prog, processed, err)
	}
	// seed a settled bet and resume via a new batch
	seedSettledBet(t, s.pool, "rb4", 100)
	if _, err := s.StartBatchRecalc(ctx, BatchRecalcRequest{TenantID: "t1", RoundID: "r1", ReasonCode: "BOB_RECALC_PROVIDER", RuleVersion: "v2", BatchID: "batch2"}); err != nil {
		t.Fatal(err)
	}
	prog, processed, err = s.RunBatchChunk(ctx, "t1", "batch2")
	if err != nil || processed != 1 || prog.LastBetID != "rb4" {
		t.Fatalf("resume failed: prog=%+v processed=%d err=%v", prog, processed, err)
	}
	if err := s.SetBatchCancel(ctx, "t1", "batch2"); err != nil {
		t.Fatal(err)
	}
	prog, _, _ = s.RunBatchChunk(ctx, "t1", "batch2")
	if !prog.Canceled {
		t.Fatalf("batch not canceled: %+v", prog)
	}
}

func TestAdjustmentStats(t *testing.T) {
	s, _, _ := recalcStore(t)
	seedSettledBet(t, s.pool, "rb5", 100)
	ctx := context.Background()
	if _, err := s.Recalc(ctx, RecalcRequest{TenantID: "t1", BetID: "rb5", ReasonCode: "BOB_RECALC_ODDS_WRONG", RuleVersion: "v2", CorrectedPayoutMinor: 150, WalletAccountID: 100}); err != nil {
		t.Fatal(err)
	}
	stats, err := s.GetAdjustmentStats(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 || stats[0].Count != 1 || stats[0].ReasonCounts["BOB_RECALC_ODDS_WRONG"] != 1 {
		t.Fatalf("bad stats: %+v", stats)
	}
}
