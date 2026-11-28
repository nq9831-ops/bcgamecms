package vip

import (
	"context"
	"math"
	"testing"

	"bcgame/internal/ledger"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCalculateRebateRoundsDownAndHandlesBoundaries(t *testing.T) {
	for _, tc := range []struct {
		stake  int64
		rateBP int16
		want   int64
	}{
		{199, 500, 9},
		{199, 0, 0},
		{199, 10000, 199},
		{math.MaxInt64, 10000, math.MaxInt64},
	} {
		got, err := CalculateRebate(tc.stake, tc.rateBP)
		if err != nil || got != tc.want {
			t.Fatalf("stake=%d rate=%d: got=%d err=%v want=%d", tc.stake, tc.rateBP, got, err, tc.want)
		}
	}
}

func TestCalculateRebateRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		stake  int64
		rateBP int16
	}{{-1, 500}, {0, 500}, {1, -1}, {1, 10001}} {
		if _, err := CalculateRebate(tc.stake, tc.rateBP); err == nil {
			t.Fatalf("expected stake=%d rate=%d to fail", tc.stake, tc.rateBP)
		}
	}
}

func vipMember(t *testing.T, pool *pgxpool.Pool, userID string, turnover int64) {
	t.Helper()
	if _, err := NewStore(pool, "t1").EvaluateTier(context.Background(), userID, turnover); err != nil {
		t.Fatalf("evaluate member: %v", err)
	}
}

func queryRebate(t *testing.T, pool *pgxpool.Pool, betID string) RebateRecord {
	t.Helper()
	var record RebateRecord
	if err := pool.QueryRow(context.Background(), `
		SELECT bet_id,user_id,currency,journal_no,stake_minor,rate_bp,amount_minor,status
		FROM rebate_records WHERE tenant_id='t1' AND bet_id=$1`, betID).
		Scan(&record.BetID, &record.UserID, &record.Currency, &record.JournalNo, &record.StakeMinor, &record.RateBP, &record.AmountMinor, &record.Status); err != nil {
		t.Fatalf("query rebate: %v", err)
	}
	return record
}

func assertVIPJournalCount(t *testing.T, pool *pgxpool.Pool, journalNo string, want int) {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM ledger_journals WHERE journal_no=$1`, journalNo).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("journal count = %d, want %d", count, want)
	}
}

func assertVIPBalance(t *testing.T, lg *ledger.Store, pool *pgxpool.Pool, tenantID, userID, subject, currency string, want int64) {
	t.Helper()
	query := `
		SELECT a.id FROM ledger_accounts a
		JOIN account_balances b ON b.account_id=a.id
		WHERE a.tenant_id=$1 AND a.currency=$2 AND a.subject=$3`
	args := []any{tenantID, currency, subject}
	if userID != "" {
		query += ` AND a.user_id=$4 AND a.kind=1`
		args = append(args, userID)
	}
	var accountID int64
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	available, frozen, pending, bonus, err := lg.GetBalance(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if available != want || frozen != 0 || pending != 0 || bonus != 0 {
		t.Fatalf("balances=%d/%d/%d/%d, want %d/0/0/0", available, frozen, pending, bonus, want)
	}
}

func TestRebateUsesMemberCurrencyAndRejectsMismatch(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	if _, err := s.EvaluateTier(context.Background(), "usd-user", 1000, "USD"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Rebate(context.Background(), lg, "usd-user", 199, "bet-usd", "USD")
	if err != nil || got.Currency != "USD" || got.AmountMinor != 9 {
		t.Fatalf("USD rebate=%+v err=%v", got, err)
	}
	assertVIPBalance(t, lg, ledgerPool, "t1", "usd-user", "USER_WALLET", "USD", 9)
	assertVIPBalance(t, lg, ledgerPool, "t1", "", "PLATFORM_REVENUE", "USD", -9)

	if _, err := s.EvaluateTier(context.Background(), "cny-user", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rebate(context.Background(), lg, "cny-user", 199, "bet-mismatch", "USD"); err == nil {
		t.Fatal("expected a bet currency mismatch to fail")
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet-mismatch", 0)
}

func TestRebateRetryPostsOnce(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 1000)
	s := NewStore(pool, "t1")
	for i := 0; i < 2; i++ {
		got, err := s.Rebate(context.Background(), lg, "u1", 199, "bet1")
		if err != nil || got.AmountMinor != 9 || got.Status != RebateSettled || got.RateBP != 500 {
			t.Fatalf("rebate %d: %+v %v", i, got, err)
		}
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet1", 1)
	assertVIPBalance(t, lg, ledgerPool, "t1", "u1", "USER_WALLET", "CNY", 9)
	assertVIPBalance(t, lg, ledgerPool, "t1", "", "PLATFORM_REVENUE", "CNY", -9)
	stored := queryRebate(t, pool, "bet1")
	if stored.UserID != "u1" || stored.Currency != "CNY" || stored.StakeMinor != 199 || stored.JournalNo != "rebate:bet1" {
		t.Fatalf("stored=%+v", stored)
	}
}

func TestRebateRejectsSameBetWithDifferentStake(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 1000)
	s := NewStore(pool, "t1")
	if _, err := s.Rebate(context.Background(), lg, "u1", 199, "bet1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rebate(context.Background(), lg, "u1", 200, "bet1"); err == nil {
		t.Fatal("expected changed stake to conflict")
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet1", 1)
	assertVIPBalance(t, lg, ledgerPool, "t1", "u1", "USER_WALLET", "CNY", 9)
}

func TestRebateZeroRateHasNoJournal(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 999)
	got, err := NewStore(pool, "t1").Rebate(context.Background(), lg, "u1", 199, "bet-zero")
	if err != nil || got.AmountMinor != 0 || got.Status != RebateSettled {
		t.Fatalf("rebate=%+v err=%v", got, err)
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet-zero", 0)
}

func TestRebateRequiresMemberAndValidBet(t *testing.T) {
	pool, lg, _ := setupVIP(t)
	seedTiers(t, pool, "t1")
	s := NewStore(pool, "t1")
	if _, err := s.Rebate(context.Background(), lg, "missing", 199, "bet1"); err == nil {
		t.Fatal("expected missing member to fail")
	}
	vipMember(t, pool, "u1", 1000)
	if _, err := s.Rebate(context.Background(), lg, "u1", 199, ""); err == nil {
		t.Fatal("expected empty bet id to fail")
	}
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM rebate_records`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("record count = %d", count)
	}
}

func TestRebateLedgerFailureThenRetry(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 1000)
	downPool := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=vip_down")
	t.Cleanup(downPool.Close)
	down := ledger.NewStore(downPool)
	s := NewStore(pool, "t1")
	if _, err := s.Rebate(context.Background(), down, "u1", 199, "bet1"); err == nil {
		t.Fatal("expected ledger outage to fail")
	}
	if got := queryRebate(t, pool, "bet1"); got.Status != RebatePending {
		t.Fatalf("record after outage=%+v", got)
	}
	got, err := s.Rebate(context.Background(), lg, "u1", 199, "bet1")
	if err != nil || got.Status != RebateSettled {
		t.Fatalf("retry=%+v err=%v", got, err)
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet1", 1)
	assertVIPBalance(t, lg, ledgerPool, "t1", "u1", "USER_WALLET", "CNY", 9)
}

func TestRebateHealsCommittedJournal(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 1000)
	downPool := mustPool(t, "", "postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=vip_down")
	t.Cleanup(downPool.Close)
	s := NewStore(pool, "t1")
	if _, err := s.Rebate(context.Background(), ledger.NewStore(downPool), "u1", 199, "bet-heal"); err == nil {
		t.Fatal("expected initial ledger outage")
	}
	walletID, err := lg.CreateAccount(context.Background(), "t1", "u1", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	platformID, err := lg.EnsurePlatformAccount(context.Background(), "t1", "PLATFORM_REVENUE", "CNY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lg.Post(context.Background(), ledger.PostParams{
		TenantID: "t1", JournalNo: "rebate:bet-heal", BizType: "rebate", BizRef: "bet-heal",
		Currency: "CNY", OperatorType: 1, OperatorID: "system",
		Entries: []ledger.Entry{
			{AccountID: platformID, Bucket: 1, Direction: "D", Amount: 9},
			{AccountID: walletID, Bucket: 1, Direction: "C", Amount: 9},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Rebate(context.Background(), lg, "u1", 199, "bet-heal")
	if err != nil || got.Status != RebateSettled {
		t.Fatalf("heal=%+v err=%v", got, err)
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet-heal", 1)
	assertVIPBalance(t, lg, ledgerPool, "t1", "u1", "USER_WALLET", "CNY", 9)
}

func TestRebateConcurrentSameBetPostsOnce(t *testing.T) {
	pool, lg, ledgerPool := setupVIP(t)
	seedTiers(t, pool, "t1")
	vipMember(t, pool, "u1", 1000)
	s := NewStore(pool, "t1")
	start := make(chan struct{})
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			<-start
			_, err := s.Rebate(context.Background(), lg, "u1", 199, "bet-concurrent")
			results <- err
		}()
	}
	close(start)
	for i := 0; i < 8; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	assertVIPJournalCount(t, ledgerPool, "rebate:bet-concurrent", 1)
	assertVIPBalance(t, lg, ledgerPool, "t1", "u1", "USER_WALLET", "CNY", 9)
}
